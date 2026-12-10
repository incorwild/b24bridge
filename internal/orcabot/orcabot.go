// Package orcabot hands the bridge's events to a bot in Orca on this computer
// with the orca CLI (`orca orchestration send`), with no webhook or cloud in
// between. Each task gets a chat of its own: the first event opens it, the
// next ones — a move back, a comment — land in the same chat.
package orcabot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// DefaultCLI is where Orca for macOS keeps its command.
const DefaultCLI = "/Applications/Orca.app/Contents/Resources/bin/orca"

// Message is one piece of work for the bot.
type Message struct {
	// Key names the conversation: messages with the same key go to one chat,
	// found by its title, which starts with the key (e.g. "Б24 #12488").
	Key string
	// Subject follows the key in the first message's subject, which titles
	// the chat.
	Subject string
	Body    string
}

// Runner runs the orca CLI with stdin and returns its output.
type Runner func(ctx context.Context, args []string, stdin string) ([]byte, error)

type Bot struct {
	Name string // the bot's name in Orca, e.g. "Иншкола"
	Run  Runner
	Log  *slog.Logger
	// Retry is the pauses between tries. Default 10s, 1m, 5m, 15m.
	Retry []time.Duration
	// Workspace is the Orca workspace for the bridge's own terminal (a
	// selector such as "path:/…"); the first one Orca lists when empty.
	Workspace string

	queue chan Message
	// mu makes one delivery at a time: a button press and a queued event must
	// not both make the bridge's terminal or the same chat.
	mu sync.Mutex
}

// New makes a bot that runs cli (DefaultCLI or the one on PATH when empty).
func New(name, cli string, log *slog.Logger) *Bot {
	if cli == "" {
		cli = DefaultCLI
		if _, err := os.Stat(cli); err != nil {
			if p, err := exec.LookPath("orca"); err == nil {
				cli = p
			}
		}
	}
	return &Bot{Name: name, Log: log, Run: func(ctx context.Context, args []string, stdin string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, cli, args...)
		cmd.Stdin = strings.NewReader(stdin)
		var errb bytes.Buffer
		cmd.Stderr = &errb
		out, err := cmd.Output()
		if err != nil {
			return out, fmt.Errorf("%s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(errb.String()))
		}
		return out, nil
	}}
}

// Start delivers queued messages one at a time until ctx ends.
func (b *Bot) Start(ctx context.Context) {
	b.queue = make(chan Message, 200)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-b.queue:
				b.deliverWithRetry(ctx, m)
			}
		}
	}()
}

// Enqueue hands m over without waiting; a full queue drops it with a log line.
func (b *Bot) Enqueue(m Message) {
	select {
	case b.queue <- m:
	default:
		b.Log.Error("orca bot: queue full, event dropped", "bot", b.Name, "key", m.Key)
	}
}

func (b *Bot) deliverWithRetry(ctx context.Context, m Message) {
	waits := b.Retry
	if waits == nil {
		waits = []time.Duration{10 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute}
	}
	for try := 0; ; try++ {
		err := b.Deliver(ctx, m)
		if err == nil {
			return
		}
		if errors.Is(err, errSent) || try >= len(waits) {
			b.Log.Error("orca bot: not delivered", "bot", b.Name, "key", m.Key, "err", err)
			return
		}
		b.Log.Warn("orca bot: retry", "bot", b.Name, "key", m.Key, "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(waits[try]):
		}
	}
}

// Check tells at start whether the bridge can send from here: Orca running,
// the bot known and the bridge's own terminal there.
func (b *Bot) Check(ctx context.Context) error {
	if _, _, err := b.findChat(ctx, "\x00"); err != nil {
		return err
	}
	_, err := b.sender(ctx)
	return err
}

// senderTitle names the bridge's own terminal in Orca.
const senderTitle = "b24bridge"

// sender returns the handle of the bridge's terminal, making one when there
// is none. Orca sends mail only on behalf of a terminal, and a service has no
// terminal of its own; another pane's handle would act on its mailbox.
func (b *Bot) sender(ctx context.Context) (string, error) {
	var list struct {
		Terminals []struct {
			Handle    string `json:"handle"`
			Title     string `json:"title"`
			Connected bool   `json:"connected"`
			Orphaned  bool   `json:"orphaned"`
		} `json:"terminals"`
	}
	if err := b.query(ctx, &list, "terminal", "list"); err != nil {
		return "", err
	}
	for _, t := range list.Terminals {
		if t.Title == senderTitle && t.Connected && !t.Orphaned {
			return t.Handle, nil
		}
	}
	// Orca orphans the bridge's terminal after a while; close such leftovers
	// before making a new one, or they pile up.
	for _, t := range list.Terminals {
		if t.Title == senderTitle {
			if err := b.query(ctx, &struct{}{}, "terminal", "close", "--terminal", t.Handle); err != nil {
				b.Log.Warn("orca bot: old terminal not closed", "handle", t.Handle, "err", err)
			}
		}
	}
	ws := b.Workspace
	if ws == "" {
		var wl struct {
			Worktrees []struct {
				ID string `json:"id"`
			} `json:"worktrees"`
		}
		if err := b.query(ctx, &wl, "worktree", "list"); err != nil {
			return "", err
		}
		if len(wl.Worktrees) == 0 {
			return "", errors.New("orca has no workspace for the bridge's terminal: add a project")
		}
		ws = "id:" + wl.Worktrees[0].ID
	}
	var made struct {
		Terminal struct {
			Handle string `json:"handle"`
		} `json:"terminal"`
	}
	if err := b.query(ctx, &made, "terminal", "create", "--worktree", ws, "--title", senderTitle); err != nil {
		return "", err
	}
	if made.Terminal.Handle == "" {
		return "", errors.New("orca terminal create: no handle")
	}
	b.Log.Info("orca bot: made the bridge's terminal", "handle", made.Terminal.Handle)
	return made.Terminal.Handle, nil
}

// query runs an orca command and reads the result of its --json answer.
func (b *Bot) query(ctx context.Context, result any, args ...string) error {
	qctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, err := b.Run(qctx, append(args, "--json"), "")
	if err != nil {
		return err
	}
	var res struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	what := "orca " + strings.Join(args[:2], " ")
	if err := json.Unmarshal(out, &res); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	if !res.OK {
		return fmt.Errorf("%s: not ok: %.200s", what, out)
	}
	if err := json.Unmarshal(res.Result, result); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// errSent marks a failure after which the message may have gone out: it is
// not retried, so that the bot never gets it twice.
var errSent = errors.New("the send may have gone through")

// Deliver sends m to the bot's chat for m.Key, or to a new chat titled by
// the key and subject.
func (b *Bot) Deliver(ctx context.Context, m Message) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	chat, _, err := b.findChat(ctx, m.Key)
	if err != nil {
		return err
	}
	if chat == "" {
		chat = "new"
	}
	from, err := b.sender(ctx)
	if err != nil {
		return err
	}
	args := []string{"orchestration", "send", "--from", from, "--to", "bot:" + b.Name, "--type", "handoff",
		"--chat", chat, "--subject", m.Key + ": " + m.Subject, "--body-file", "-", "--json"}
	sctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := b.Run(sctx, args, m.Body)
	if err != nil {
		if sctx.Err() != nil {
			return fmt.Errorf("%w: %v", errSent, err)
		}
		return err
	}
	var res struct {
		OK    bool `json:"ok"`
		Error any  `json:"error"`
	}
	if json.Unmarshal(out, &res) == nil && !res.OK {
		return fmt.Errorf("orca refused: %v", res.Error)
	}
	b.Log.Info("orca bot: delivered", "bot", b.Name, "key", m.Key, "chat", chat)
	b.dropSender(ctx, m.Key)
	return nil
}

var renameWait = time.Second

// dropSender renames the task's chat to start with its key: Orca puts the
// sender before the title ("your owner's agent: "). The message is sent by
// now, so a failure is only logged.
func (b *Bot) dropSender(ctx context.Context, key string) {
	// A new chat may take a moment to show up in the list.
	for try := 0; try < 3; try++ {
		id, title, err := b.findChat(ctx, key)
		if err == nil && id != "" {
			if i := strings.Index(title, key+":"); i > 0 {
				err = b.query(ctx, &struct{}{}, "chat", "rename", "--session", id, "--name", title[i:])
				if err != nil {
					b.Log.Warn("orca bot: chat not renamed", "key", key, "err", err)
				}
			}
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(renameWait):
		}
	}
}

// findChat returns the id and title of the bot's open chat whose title has the
// key, "" when there is none. Orca titles a chat from its first subject, and may
// put a sender before it ("your owner's agent: Б24 #12488: …").
func (b *Bot) findChat(ctx context.Context, key string) (string, string, error) {
	var res struct {
		Chats []struct {
			ID     string `json:"id"`
			Title  string `json:"title"`
			Home   bool   `json:"home"`
			Closed bool   `json:"closed"`
			Last   int64  `json:"lastActivityAt"`
		} `json:"chats"`
	}
	if err := b.query(ctx, &res, "bot", "chats", "--bot", b.Name); err != nil {
		return "", "", err
	}
	mark := key + ":"
	var id, title string
	var last int64
	for _, c := range res.Chats {
		if c.Closed || c.Home || !titleHas(c.Title, mark) {
			continue
		}
		if id == "" || c.Last > last {
			id, title, last = c.ID, c.Title, c.Last
		}
	}
	return id, title, nil
}

// titleHas tells whether the title starts with mark, alone or after a
// sender label ("…: Б24 #12488: …"). "Б24 #12:" is not in "Б24 #123: …".
func titleHas(title, mark string) bool {
	return strings.HasPrefix(title, mark) || strings.Contains(title, ": "+mark)
}
