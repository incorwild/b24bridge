package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// defaultTokenFile is where the bridge, the Orca plugin and `b24bridge mcp`
// look for the API token when API_TOKEN is not set.
func defaultTokenFile() string {
	h, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(h, ".config", "b24bridge", "token")
}

// readToken returns API_TOKEN, or the first line of API_TOKEN_FILE (default
// ~/.config/b24bridge/token).
func readToken() (string, error) {
	if t := strings.TrimSpace(os.Getenv("API_TOKEN")); t != "" {
		return t, nil
	}
	f := os.Getenv("API_TOKEN_FILE")
	if f == "" {
		f = defaultTokenFile()
	}
	if f == "" {
		return "", nil
	}
	b, err := os.ReadFile(f)
	if errors.Is(err, os.ErrNotExist) && os.Getenv("API_TOKEN_FILE") == "" {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if fi, err := os.Stat(f); err == nil && fi.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(os.Stderr, "warning: %s is readable by other users (mode %04o); run: chmod 600 %s\n", f, fi.Mode().Perm(), f)
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line), nil
}

// defaultBridgeURL is where a bridge is expected when nothing says otherwise.
const defaultBridgeURL = "http://127.0.0.1:3077"

// bridgeURL says where the bridge runs, for `b24bridge mcp` (the Orca plugin
// reads the same file). In order: B24BRIDGE_URL, the first line of
// API_URL_FILE (default ~/.config/b24bridge/url), "http://" + LISTEN_ADDR,
// then the default. A bridge on another machine (a Tailscale address, say) is
// set once in that file.
func bridgeURL() (string, error) {
	raw := strings.TrimSpace(os.Getenv("B24BRIDGE_URL"))
	if raw == "" {
		f := os.Getenv("API_URL_FILE")
		if f == "" {
			if h, err := os.UserHomeDir(); err == nil {
				f = filepath.Join(h, ".config", "b24bridge", "url")
			}
		}
		if b, err := os.ReadFile(f); err == nil {
			line, _, _ := strings.Cut(string(b), "\n")
			raw = strings.TrimSpace(line)
		} else if !errors.Is(err, os.ErrNotExist) && f != "" && os.Getenv("API_URL_FILE") != "" {
			return "", fmt.Errorf("read API_URL_FILE: %w", err)
		}
	}
	if raw == "" {
		raw = defaultBridgeURL
		if a := strings.TrimSpace(os.Getenv("LISTEN_ADDR")); a != "" {
			raw = "http://" + a
		}
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("bridge address %q: want http://host:port", raw)
	}
	return strings.TrimRight(raw, "/"), nil
}

// runMCPProxy serves MCP over stdio by forwarding each JSON-RPC message to
// the bridge's streamable HTTP endpoint. It lets agents that start MCP
// servers as commands (Orca plugins may not put tokens in their manifest)
// reach /mcp with the token from the token file.
func runMCPProxy(in io.Reader, out io.Writer) error {
	token, err := readToken()
	if err != nil {
		return fmt.Errorf("read token: %w", err)
	}
	if token == "" {
		return errors.New("no token: set API_TOKEN or put it in ~/.config/b24bridge/token")
	}
	base, err := bridgeURL()
	if err != nil {
		return err
	}
	p := &mcpProxy{url: base + "/mcp", token: token, out: out,
		http: &http.Client{Timeout: 5 * time.Minute}}

	// tools/call may take long; run those concurrently so a slow call does
	// not hold up the rest (including notifications/cancelled). Everything
	// else stays in order.
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	do := func(line []byte) {
		if err := p.forward(context.Background(), line); err != nil {
			fmt.Fprintln(os.Stderr, "b24bridge mcp:", err)
			p.replyError(line, err)
		}
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if !isToolCall(line) {
			do(line)
			continue
		}
		line = bytes.Clone(line) // the scanner reuses its buffer
		slots <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-slots; wg.Done() }()
			do(line)
		}()
	}
	wg.Wait()
	return sc.Err()
}

func isToolCall(msg []byte) bool {
	var m struct {
		Method string `json:"method"`
	}
	return json.Unmarshal(msg, &m) == nil && m.Method == "tools/call"
}

type mcpProxy struct {
	url, token string
	session    string
	out        io.Writer
	http       *http.Client

	mu sync.Mutex // guards session and out
}

func (p *mcpProxy) forward(ctx context.Context, msg []byte) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, p.url, bytes.NewReader(msg))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+p.token)
	p.mu.Lock()
	session := p.session
	p.mu.Unlock()
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	resp, err := p.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if s := resp.Header.Get("Mcp-Session-Id"); s != "" {
		p.mu.Lock()
		p.session = s
		p.mu.Unlock()
	}
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
		return nil // a notification or response from the client
	}
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("bridge answered %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return p.copySSE(resp.Body)
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	return p.write(bytes.TrimSpace(b))
}

// copySSE writes the data of each event as one line.
func (p *mcpProxy) copySSE(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	var data []byte
	for sc.Scan() {
		l := sc.Bytes()
		switch {
		case len(l) == 0:
			if len(data) > 0 {
				if err := p.write(data); err != nil {
					return err
				}
				data = nil
			}
		case bytes.HasPrefix(l, []byte("data:")):
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(bytes.TrimPrefix(l, []byte("data:")), []byte(" "))...)
		}
	}
	if len(data) > 0 {
		return p.write(data)
	}
	return sc.Err()
}

func (p *mcpProxy) write(msg []byte) error {
	if len(msg) == 0 {
		return nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, msg); err != nil {
		return fmt.Errorf("bridge sent non-JSON: %.200s", msg)
	}
	compact.WriteByte('\n')
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.out.Write(compact.Bytes())
	return err
}

// replyError answers a failed request so the agent does not wait forever.
func (p *mcpProxy) replyError(msg []byte, cause error) {
	var req struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(msg, &req) != nil || len(req.ID) == 0 || string(req.ID) == "null" {
		return
	}
	b, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": req.ID,
		"error": map[string]any{"code": -32000, "message": "b24bridge unreachable: " + cause.Error()},
	})
	_ = p.write(b)
}
