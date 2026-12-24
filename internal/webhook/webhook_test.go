package webhook

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeliverSignsAndRetries(t *testing.T) {
	var hits atomic.Int32
	got := make(chan string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(500)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-Hub-Signature-256") != "sha256="+Sign(body, "secret") {
			t.Error("bad signature")
		}
		got <- string(body)
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s := &Sender{URLs: []string{srv.URL}, Secret: "secret", SkipFromMe: true}
	s.Start(ctx, 1)
	s.Enqueue("message", true, map[string]string{"skip": "me"}) // own message: filtered
	s.Enqueue("message", false, map[string]string{"a": "b"})

	select {
	case b := <-got:
		if b != `{"a":"b"}` {
			t.Fatalf("body %s", b)
		}
	case <-ctx.Done():
		t.Fatal("timeout")
	}
	if hits.Load() != 2 {
		t.Fatalf("expected 2 attempts, got %d", hits.Load())
	}
}

func TestEventFilter(t *testing.T) {
	s := &Sender{Events: map[string]bool{"message": true}}
	if !s.Wants("message") || s.Wants("message.reaction") {
		t.Fatal("filter broken")
	}
	if !(&Sender{}).Wants("anything") {
		t.Fatal("empty filter must pass all")
	}
}

func TestAuthHeaders(t *testing.T) {
	for _, c := range []struct {
		secret, bearer, wantAuth string
		wantSig                  bool
	}{
		{"", "tok", "Bearer tok", false},
		{"secret", "", "", true},
		{"secret", "tok", "Bearer tok", true},
	} {
		got := make(chan http.Header, 1)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got <- r.Header }))
		s := &Sender{Secret: c.secret, Bearer: c.bearer, MaxAttempts: 1, Client: srv.Client()}
		if err := s.deliver(context.Background(), job{url: srv.URL, body: []byte("{}")}); err != nil {
			t.Fatal(err)
		}
		h := <-got
		if h.Get("Authorization") != c.wantAuth || (h.Get("X-Hub-Signature-256") != "") != c.wantSig {
			t.Errorf("%+v: Authorization %q, signature %q", c, h.Get("Authorization"), h.Get("X-Hub-Signature-256"))
		}
		srv.Close()
	}
}

func TestDeliverReportsWhetherAnyoneAccepted(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer ok.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }))
	defer bad.Close()
	for _, c := range []struct {
		urls   []string
		event  string
		failed bool
	}{
		{nil, "inbox.batch", false},
		{[]string{ok.URL}, "inbox.batch", false},
		{[]string{bad.URL}, "inbox.batch", true},
		{[]string{bad.URL, ok.URL}, "inbox.batch", false},
		{[]string{bad.URL}, "unwanted", false},
	} {
		ctx, cancel := context.WithCancel(context.Background())
		s := &Sender{URLs: c.urls, MaxAttempts: 1, Events: map[string]bool{"inbox.batch": true}}
		s.Start(ctx, 0)
		if err := s.Deliver(ctx, c.event, map[string]int{}); (err != nil) != c.failed {
			t.Errorf("%+v: %v", c, err)
		}
		cancel()
	}
}
