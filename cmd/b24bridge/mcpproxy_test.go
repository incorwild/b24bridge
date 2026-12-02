package main

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestReadToken(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("API_TOKEN", "")
	t.Setenv("API_TOKEN_FILE", "")
	if tok, err := readToken(); err != nil || tok != "" {
		t.Fatalf("no file: %q %v", tok, err)
	}
	f := filepath.Join(dir, ".config", "b24bridge", "token")
	_ = os.MkdirAll(filepath.Dir(f), 0o700)
	_ = os.WriteFile(f, []byte("  abc123  \nignored\n"), 0o600)
	if tok, _ := readToken(); tok != "abc123" {
		t.Fatalf("default file: %q", tok)
	}
	t.Setenv("API_TOKEN_FILE", filepath.Join(dir, "missing"))
	if _, err := readToken(); err == nil {
		t.Fatal("an explicit missing file must fail")
	}
	t.Setenv("API_TOKEN", "fromenv")
	if tok, _ := readToken(); tok != "fromenv" {
		t.Fatalf("env wins: %q", tok)
	}
}

func TestMCPProxy(t *testing.T) {
	var sessions []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(401)
			return
		}
		sessions = append(sessions, r.Header.Get("Mcp-Session-Id"))
		b, _ := io.ReadAll(r.Body)
		switch {
		case strings.Contains(string(b), `"initialize"`):
			w.Header().Set("Mcp-Session-Id", "s1")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
		case strings.Contains(string(b), `"notifications/initialized"`):
			w.WriteHeader(202)
		case strings.Contains(string(b), `"boom"`):
			w.WriteHeader(500)
			fmt.Fprint(w, "kaput")
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\ndata: \"id\":2,\"result\":{}}\n\n")
		}
	}))
	defer srv.Close()
	t.Setenv("API_TOKEN", "secret-token")
	t.Setenv("B24BRIDGE_URL", srv.URL)

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}
{"jsonrpc":"2.0","method":"notifications/initialized"}

{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"boom"}
`)
	var out bytes.Buffer
	if err := runMCPProxy(in, &out); err != nil {
		t.Fatal(err)
	}
	want := `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}
{"jsonrpc":"2.0","id":2,"result":{}}
{"error":{"code":-32000,"message":"b24bridge unreachable: bridge answered 500: kaput"},"id":3,"jsonrpc":"2.0"}
`
	if out.String() != want {
		t.Fatalf("got\n%s\nwant\n%s", out.String(), want)
	}
	if strings.Join(sessions, ",") != ",s1,s1,s1" {
		t.Fatalf("sessions %v", sessions)
	}
}

// A slow tools/call must not hold up other messages: the tools/list behind
// it reaches the bridge while the call is still pending. (The order of the
// two answers is not fixed, so they are compared as a set.)
func TestMCPProxyToolCallsDoNotBlock(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(b), `"tools/call"`) {
			select {
			case <-release:
			case <-time.After(5 * time.Second): // serial proxy: tools/list never came
			}
			fmt.Fprint(w, `{"jsonrpc":"2.0","id":1,"result":{"slow":true}}`)
			return
		}
		close(release)
		fmt.Fprint(w, `{"jsonrpc":"2.0","id":2,"result":{}}`)
	}))
	defer srv.Close()
	t.Setenv("API_TOKEN", "secret-token")
	t.Setenv("B24BRIDGE_URL", srv.URL)

	in := strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
`)
	var out bytes.Buffer
	if err := runMCPProxy(in, &out); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(out.String()), "\n")
	slices.Sort(got)
	want := []string{`{"jsonrpc":"2.0","id":1,"result":{"slow":true}}`, `{"jsonrpc":"2.0","id":2,"result":{}}`}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestBridgeURL(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("B24BRIDGE_URL", "")
	t.Setenv("API_URL_FILE", "")
	t.Setenv("LISTEN_ADDR", "")
	if u, err := bridgeURL(); err != nil || u != "http://127.0.0.1:3077" {
		t.Fatalf("default: %q %v", u, err)
	}
	t.Setenv("LISTEN_ADDR", "127.0.0.1:4000")
	if u, _ := bridgeURL(); u != "http://127.0.0.1:4000" {
		t.Fatalf("listen addr: %q", u)
	}
	f := filepath.Join(dir, ".config", "b24bridge", "url")
	_ = os.MkdirAll(filepath.Dir(f), 0o700)
	_ = os.WriteFile(f, []byte("  http://mac-mini.example.ts.net:3077/ \nignored\n"), 0o600)
	if u, err := bridgeURL(); err != nil || u != "http://mac-mini.example.ts.net:3077" {
		t.Fatalf("file: %q %v", u, err)
	}
	t.Setenv("B24BRIDGE_URL", "https://example.test")
	if u, _ := bridgeURL(); u != "https://example.test" {
		t.Fatalf("env wins: %q", u)
	}
	for _, bad := range []string{"mac-mini:3077", "ftp://x", "http://"} {
		t.Setenv("B24BRIDGE_URL", bad)
		if _, err := bridgeURL(); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	t.Setenv("B24BRIDGE_URL", "")
	t.Setenv("API_URL_FILE", filepath.Join(dir, "missing"))
	if u, err := bridgeURL(); err != nil || u != "http://127.0.0.1:4000" {
		t.Fatalf("a missing explicit file is not fatal: %q %v", u, err)
	}
}
