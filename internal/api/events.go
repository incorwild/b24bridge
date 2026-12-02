package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Hub fans bridge events out to /events subscribers (Server-Sent Events).
// Slow subscribers lose events rather than block the bridge; each event has
// an increasing id so a client can tell it missed some and re-list.
type Hub struct {
	mu   sync.Mutex
	subs map[*sub]struct{}
}

type sub struct {
	ch    chan hubEvent
	types map[string]bool // nil = all
	// seq numbers the events this subscriber asked for, so a gap in the ids it
	// sees means events were lost to it, not that others were filtered out.
	seq int64
}

type hubEvent struct {
	id   int64
	name string
	data []byte
}

func NewHub() *Hub { return &Hub{subs: map[*sub]struct{}{}} }

// Publish sends payload as event name to every subscriber that wants it.
func (h *Hub) Publish(name string, payload any) {
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs {
		if s.types != nil && !s.types[name] && !s.types[prefix(name)] {
			continue
		}
		s.seq++
		ev := hubEvent{id: s.seq, name: name, data: data}
		select {
		case s.ch <- ev:
		default: // subscriber too slow; it sees the gap in ids
		}
	}
}

// prefix turns "task.updated" into "task.*".
func prefix(name string) string {
	if i := strings.IndexByte(name, '.'); i > 0 {
		return name[:i] + ".*"
	}
	return name
}

func (h *Hub) subscribe(types map[string]bool) *sub {
	s := &sub{ch: make(chan hubEvent, 64), types: types}
	h.mu.Lock()
	h.subs[s] = struct{}{}
	h.mu.Unlock()
	return s
}

func (h *Hub) unsubscribe(s *sub) {
	h.mu.Lock()
	delete(h.subs, s)
	h.mu.Unlock()
}

// heartbeat keeps proxies and the client's idle timer from closing the stream.
var heartbeat = 25 * time.Second

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	var types map[string]bool
	if t := r.URL.Query().Get("types"); t != "" {
		types = map[string]bool{}
		for _, p := range strings.Split(t, ",") {
			if p = strings.TrimSpace(p); p != "" {
				types[p] = true
			}
		}
	}
	sb := s.Events.subscribe(types)
	defer s.Events.unsubscribe(sb)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, ": connected\n\n")
	fl.Flush()

	t := time.NewTicker(heartbeat)
	defer t.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-t.C:
			fmt.Fprint(w, ": ping\n\n")
			fl.Flush()
		case ev := <-sb.ch:
			fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.id, ev.name, ev.data)
			fl.Flush()
		}
	}
}
