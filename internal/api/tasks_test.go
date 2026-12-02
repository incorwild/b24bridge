package api

import (
	"bufio"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTasksList(t *testing.T) {
	e := newEnv(t)
	code, out := e.do(t, "GET", "/tasks?limit=52", "")
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	ts := out["tasks"].([]any)
	if len(ts) != 52 {
		t.Fatalf("got %d tasks, want 52 (two pages, capped)", len(ts))
	}
	first := ts[0].(map[string]any)
	if first["status"] != "in_progress" || first["my_role"] != "responsible" || first["responsible_id"] != float64(54) ||
		first["description"] != "x @Ann" || !strings.HasSuffix(first["url"].(string), "/company/personal/user/54/tasks/task/view/1/") {
		t.Fatalf("task view %v", first)
	}
	e.port.mu.Lock()
	f := e.port.taskForms[0]
	e.port.mu.Unlock()
	if f["filter[RESPONSIBLE_ID]"][0] != "54" || f["filter[<REAL_STATUS]"][0] != "5" || f["filter[AUDITOR]"] != nil {
		t.Fatalf("filter %v", f)
	}

	// Each role is asked on its own; the answers merge without repeats, newest
	// activity first, and stages are named.
	code, out = e.do(t, "GET", "/tasks?limit=200&roles=responsible,auditor", "")
	ts = out["tasks"].([]any)
	if code != 200 || len(ts) != 54 {
		t.Fatalf("merged: %d tasks %d", code, len(ts))
	}
	if top := ts[0].(map[string]any); top["id"] != float64(900) || top["stage"] != "НОВОЕ" || top["stage_id"] != float64(214) {
		t.Fatalf("first %v", ts[0])
	}

	if code, _ := e.do(t, "GET", "/tasks?roles=boss", ""); code != 400 {
		t.Fatalf("unknown role: %d", code)
	}
	if code, _ := e.do(t, "GET", "/tasks?since=yesterday", ""); code != 400 {
		t.Fatalf("bad since: %d", code)
	}
	e.port.mu.Lock()
	e.port.taskForms = nil
	e.port.mu.Unlock()
	if code, _ := e.do(t, "GET", "/tasks?status=all&since=2026-11-30T10:00:00Z", ""); code != 200 {
		t.Fatal(code)
	}
	e.port.mu.Lock()
	f = e.port.taskForms[0]
	e.port.mu.Unlock()
	if f["filter[<REAL_STATUS]"] != nil || f["filter[>ACTIVITY_DATE]"][0] != "2026-11-30T10:00:00Z" {
		t.Fatalf("filter %v", f)
	}
}

func TestTaskGet(t *testing.T) {
	e := newEnv(t)
	code, out := e.do(t, "GET", "/task/12", "")
	if code != 200 || out["title"] != "Fix" || out["status"] != "completed" || out["my_role"] != "accomplice" ||
		out["description"] != "line one" || out["deadline"] != "2026-12-01T18:00:00+03:00" || out["chat_id"] != float64(77) ||
		out["creator_id"] != float64(20) || out["group"] != nil {
		t.Fatalf("%d %v", code, out)
	}
	if code, out := e.do(t, "GET", "/task/404", ""); code != 404 || !strings.Contains(fmt.Sprint(out["error"]), "not found") {
		t.Fatalf("missing task: %d %v", code, out)
	}
	if code, _ := e.do(t, "GET", "/task/405", ""); code != 502 {
		t.Fatalf("portal error: %d", code)
	}
	if code, _ := e.do(t, "GET", "/task/abc", ""); code != 400 {
		t.Fatalf("bad id: %d", code)
	}
}

func TestEventsStream(t *testing.T) {
	e := newEnv(t)
	hub := NewHub()
	srv := httptest.NewServer((&Server{B24: e.b24, Token: token, Events: hub}).Handler())
	defer srv.Close()

	req, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/events?types=task.*,session.restored", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("%d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	rd := bufio.NewReader(resp.Body)
	if l, _ := rd.ReadString('\n'); l != ": connected\n" {
		t.Fatalf("first line %q", l)
	}
	_, _ = rd.ReadString('\n')

	hub.Publish("inbox.new", map[string]int{"id": 1}) // filtered out
	hub.Publish("task.updated", map[string]int{"task_id": 5})
	var lines []string
	done := make(chan struct{})
	go func() {
		for i := 0; i < 3; i++ {
			l, err := rd.ReadString('\n')
			if err != nil {
				break
			}
			lines = append(lines, strings.TrimSpace(l))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("no event")
	}
	if want := []string{"id: 1", "event: task.updated", `data: {"task_id":5}`}; strings.Join(lines, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", lines)
	}

	// Without the token the stream is refused.
	r2, _ := http.Get(srv.URL + "/events")
	if r2.StatusCode != 401 {
		t.Fatalf("no token: %d", r2.StatusCode)
	}
	r2.Body.Close()
}

func TestTasksLimit(t *testing.T) {
	for q, want := range map[string]int{"": 50, "limit=7": 7, "limit=500": 200, "limit=-3": 50, "limit=x": 50} {
		r := httptest.NewRequest("GET", "/tasks?"+q, nil)
		if got := tasksLimit(r); got != want {
			t.Errorf("%q: %d, want %d", q, got, want)
		}
	}
}

func TestEventIDsOfASubscriberHaveNoFalseGaps(t *testing.T) {
	hub := NewHub()
	only := hub.subscribe(map[string]bool{"task.*": true})
	all := hub.subscribe(nil)
	hub.Publish("inbox.new", 1) // not for `only`
	hub.Publish("task.updated", 2)
	hub.Publish("inbox.new", 3)
	hub.Publish("task.closed", 4)
	ids := func(s *sub) (out []int64) {
		for len(s.ch) > 0 {
			out = append(out, (<-s.ch).id)
		}
		return
	}
	if got := ids(only); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("filtered subscriber saw ids %v", got)
	}
	if got := ids(all); len(got) != 4 || got[3] != 4 {
		t.Fatalf("unfiltered subscriber saw ids %v", got)
	}
}
