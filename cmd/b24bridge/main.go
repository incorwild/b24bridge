// Command b24bridge connects to a cloud Bitrix24 portal as a signed-in user,
// forwards messenger events to webhooks and exposes an HTTP API to reply,
// read history and check read status.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"b24bridge/internal/api"
	"b24bridge/internal/bitrix"
	"b24bridge/internal/inbox"
	"b24bridge/internal/mcpserver"
	"b24bridge/internal/orcabot"
	"b24bridge/internal/tasks"
	"b24bridge/internal/webhook"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		// stdio MCP for agents, forwarded to a running bridge.
		if err := runMCPProxy(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "b24bridge mcp:", err)
			os.Exit(1)
		}
		return
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level()}))
	slog.SetDefault(log)

	cookie := os.Getenv("B24_COOKIE")
	if f := os.Getenv("B24_COOKIE_FILE"); f != "" {
		b, err := os.ReadFile(f)
		if err != nil {
			fatal("read B24_COOKIE_FILE", err)
		}
		cookie = strings.TrimSpace(string(b))
	}
	portal := os.Getenv("B24_PORTAL")
	if portal == "" || cookie == "" {
		fatal("config", errors.New("set B24_PORTAL and B24_COOKIE (or B24_COOKIE_FILE)"))
	}

	token, err := readToken()
	if err != nil {
		fatal("read API_TOKEN_FILE", err)
	}
	if len(token) < 16 {
		fatal("config", errors.New("set API_TOKEN (or put it in ~/.config/b24bridge/token) to a random string of 16+ characters (e.g. `openssl rand -hex 24`): the API can write to Bitrix24 as you"))
	}

	b24, err := bitrix.New(bitrix.Options{Portal: portal, Cookie: cookie, SessID: os.Getenv("B24_SESSID")})
	if err != nil {
		fatal("client", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	wh := &webhook.Sender{
		URLs:       splitList(os.Getenv("WEBHOOK_URLS")),
		Secret:     os.Getenv("WEBHOOK_SECRET"),
		Bearer:     strings.TrimSpace(os.Getenv("WEBHOOK_BEARER")),
		Events:     webhookEvents(os.Getenv("WEBHOOK_EVENTS"), os.Getenv("INBOX_BATCH_WINDOW")),
		SkipFromMe: os.Getenv("WEBHOOK_INCLUDE_OWN") != "true",
	}
	if len(wh.URLs) > 0 && wh.Secret == "" && wh.Bearer == "" {
		log.Warn("WEBHOOK_SECRET and WEBHOOK_BEARER are empty: receivers cannot tell the bridge from anyone else")
	}
	log.Info("webhooks", "urls", len(wh.URLs), "events", eventNames(wh.Events))
	wh.Start(ctx, 4)
	hub := api.NewHub() // GET /events

	// Session lifecycle, like device.logged_out in go-whatsapp-web-multidevice.
	var (
		startedMu sync.Mutex
		started   bool
	)
	b24.OnSessionChange(func(st bitrix.SessionState) {
		startedMu.Lock()
		defer startedMu.Unlock()
		name := "session.restored"
		if !st.Authorized {
			name = "session.logged_out"
			log.Error("logged out: sign in in a browser and POST the new Cookie header to /session/cookies", "err", st.LastError)
		} else {
			log.Info("session ok", "portal", b24.Host(), "user_id", b24.UserID())
		}
		if !started && st.Authorized {
			started = true
			return // first login at startup is not an event
		}
		started = true
		hub.Publish(name, st)
		wh.Enqueue(name, false, map[string]any{
			"event": name, "timestamp": time.Now().UTC(), "portal": b24.Host(),
			"user_id": b24.UserID(), "payload": st,
		})
	})
	if err := b24.RefreshSession(ctx); err != nil {
		fatal("login check (are the cookies fresh?)", err)
	}

	keepalive := 10 * time.Minute
	if d, err := time.ParseDuration(os.Getenv("SESSION_KEEPALIVE")); err == nil && d > 0 {
		keepalive = d
	}
	go b24.KeepAlive(ctx, keepalive, log)
	if f := os.Getenv("B24_COOKIE_FILE"); f != "" && os.Getenv("B24_COOKIE_READONLY") != "true" {
		go b24.PersistCookies(ctx, f, 30*time.Second, log)
	}

	// Inbox: what matters to the user (direct, mentions, my task chats).
	dbPath := os.Getenv("INBOX_DB")
	if dbPath == "" {
		dbPath = "inbox.db"
	}
	store, err := inbox.Open(dbPath)
	if err != nil {
		fatal("open inbox db", err)
	}
	defer store.Close()
	in := inbox.New(store, b24, b24.UserID)
	in.Filter, err = inbox.ParseFilter(
		os.Getenv("INBOX_INCLUDE_SYSTEM") == "true",
		os.Getenv("INBOX_IGNORE_BOTS") != "false",
		os.Getenv("INBOX_IGNORE_SENDERS"),
		os.Getenv("INBOX_IGNORE_TEXT"),
	)
	if err != nil {
		fatal("inbox filter", err)
	}
	// INBOX_DIRECT_ONLY=true: private messages only; tasks are not watched.
	directOnly := os.Getenv("INBOX_DIRECT_ONLY") == "true"
	in.Filter.DirectOnly = directOnly
	// ORCA_BOT: the bot in Orca on this computer that tasks are handed to from
	// the panel (orca CLI, no webhook or cloud). ORCA_BOT_EVENTS=true also
	// sends it new tasks, moves to another stage and settled dialogs by itself;
	// without it the user starts every chat.
	botEvents := os.Getenv("ORCA_BOT_EVENTS") == "true"
	var bot *orcabot.Bot
	botName := strings.TrimSpace(os.Getenv("ORCA_BOT"))
	if name := botName; name != "" {
		bot = orcabot.New(name, os.Getenv("ORCA_CLI"), log)
		bot.Workspace = os.Getenv("ORCA_WORKSPACE")
		bot.Start(ctx)
		go func() {
			if err := bot.Check(ctx); err != nil {
				log.Error("orca bot: orca CLI does not answer, events will fail", "bot", name, "err", err)
				return
			}
			log.Info("orca bot: on, can send", "bot", name)
		}()
	}
	// Bursts of messages in one dialog are reported once the sender pauses
	// (inbox.batch); with INBOX_BATCH_WINDOW=0 every item goes out as inbox.new.
	batchWindow, batchMax := 3*time.Minute, 10*time.Minute
	if d, err := time.ParseDuration(os.Getenv("INBOX_BATCH_WINDOW")); err == nil {
		batchWindow = d
	}
	if d, err := time.ParseDuration(os.Getenv("INBOX_BATCH_MAX")); err == nil && d > 0 {
		batchMax = d
	}
	if batchWindow <= 0 {
		in.OnNew = func(it inbox.Item) {
			wh.Enqueue("inbox.new", false, map[string]any{
				"event": "inbox.new", "timestamp": time.Now().UTC(), "portal": b24.Host(),
				"user_id": b24.UserID(), "payload": it,
			})
		}
	} else {
		in.EnableBatching(ctx, batchWindow, batchMax, func(b inbox.Batch) error {
			if err := wh.Deliver(ctx, "inbox.batch", map[string]any{
				"event": "inbox.batch", "timestamp": time.Now().UTC(), "portal": b24.Host(),
				"user_id": b24.UserID(), "payload": b,
			}); err != nil {
				return err // offered again later
			}
			if bot != nil && botEvents { // after the webhook: a retry must not reach the bot twice
				bot.Enqueue(orcabot.ForBatch(b))
			}
			return nil
		})
		if err := in.Resume(ctx); err != nil {
			log.Warn("inbox: resume undelivered batches", "err", err)
		}
	}
	go in.Run(ctx)
	if err := in.RecoverSending(ctx); err != nil {
		log.Warn("inbox: recover drafts", "err", err)
	}
	backfill := 24 * time.Hour
	if d, err := time.ParseDuration(os.Getenv("INBOX_BACKFILL")); err == nil {
		backfill = d
	}
	// Until when the previous run was receiving messages.
	lastListening, err := store.Listening(ctx)
	if err != nil {
		log.Warn("inbox: last listening time", "err", err)
	}
	if backfill > 0 {
		go func() {
			if err := in.BackfillGap(ctx, time.Now().Add(-backfill), lastListening); err != nil {
				log.Warn("inbox backfill", "err", err)
			}
		}()
	}

	// Task watcher: task.created / task.updated / task.closed / task.comment
	// on /events and, when listed in WEBHOOK_EVENTS, on webhooks.
	taskPoll := 2 * time.Minute
	if d, err := time.ParseDuration(os.Getenv("TASKS_POLL")); err == nil && d > 0 {
		taskPoll = d
	}
	watcher := &tasks.Watcher{
		API: b24, Me: b24.UserID, Log: log, Poll: taskPoll,
		TaskOfDialog: func(ctx context.Context, dialogID string) (int64, error) {
			m, err := in.Resolver.Meta(ctx, dialogID)
			return m.TaskID, err
		},
		Emit: func(c tasks.Change) {
			name := "task." + c.Kind
			if c.Kind == tasks.KindUpdated && slices.Contains(c.Fields, "stage") {
				// A move back ("на доработку", "Бэку") comes with what to fix,
				// usually as checklist points.
				tasks.AddChecklists(ctx, b24, &c.Task)
			}
			if bot != nil && botEvents {
				if m, ok := orcabot.ForTask(c); ok {
					bot.Enqueue(m)
				}
			}
			log.Info("task", "event", name, "task_id", c.Task.ID, "fields", c.Fields)
			hub.Publish(name, c)
			wh.Enqueue(name, false, map[string]any{
				"event": name, "timestamp": time.Now().UTC(), "portal": b24.Host(),
				"user_id": b24.UserID(), "payload": c,
			})
		},
	}
	if !directOnly {
		go func() {
			// Seeded in the background: it pages the portal and must not delay
			// startup. Chat messages that arrive meanwhile wait in the queue.
			if err := watcher.Seed(ctx); err != nil {
				log.Warn("tasks: seed (new tasks found before the first poll will be reported as new)", "err", err)
			}
			watcher.Run(ctx)
		}()
	}

	skipSystemWebhooks := os.Getenv("WEBHOOK_INCLUDE_SYSTEM") != "true"
	listener := &bitrix.Listener{
		Client: b24,
		Handle: func(ev bitrix.Event) {
			log.Debug("event", "event", ev.Event, "dialog", ev.Payload.DialogID, "message_id", ev.Payload.MessageID, "from_me", ev.Payload.IsFromMe)
			in.Enqueue(ev)
			if !directOnly {
				watcher.Message(ev)
			}
			if !forwardEvent(ev, directOnly, skipSystemWebhooks) {
				return
			}
			wh.Enqueue(ev.Event, ev.Payload.IsFromMe, ev)
		},
	}
	if backfill > 0 {
		// Whatever the gap was (channel refresh, network), fetch what it hid.
		listener.OnReconnect = func(since time.Time) {
			if err := in.Backfill(ctx, since); err != nil {
				log.Warn("inbox catch-up", "err", err)
			}
		}
	}
	go func() { _ = listener.Run(ctx) }()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				if !listener.Connected() {
					continue
				}
				if err := store.SetListening(ctx, now); err != nil {
					log.Warn("inbox: save listening time", "err", err)
				}
			}
		}
	}()

	directSend := os.Getenv("AGENT_SEND_MODE") == "direct"
	// AGENT_APPROVALS=chat: the agent asks the owner in its own chat (Orca) and
	// carries out the choice with draft_send, task_deadline_set and
	// task_result_post; drafts are no longer announced in the self chat.
	approvals := os.Getenv("AGENT_APPROVALS") == "chat"
	in.NoSelfChat = approvals
	work := watcher.Track(b24)
	results := &tasks.ResultPoster{API: b24, Store: in.Store}
	calendar, err := tasks.ParseCalendar(os.Getenv("TASKS_TIMEZONE"), os.Getenv("TASKS_DEADLINE_TIME"))
	if err != nil {
		fatal("config", err)
	}
	mcpHandler := mcpserver.Handler(mcpserver.Deps{B24: b24, Inbox: in, DirectSend: directSend, Calendar: calendar,
		Approvals: approvals, Work: work, Results: results, FilesDir: os.Getenv("FILES_DIR"),
		BotName: botName, OnTake: func(l inbox.BotLink) { hub.Publish("task.bot", l) },
		OnEstimate: func(e tasks.Estimate) { hub.Publish("task.estimate", e) },
		OnResult: func(r inbox.Result, title string) {
			hub.Publish("task.result", map[string]any{"task_id": r.TaskID, "title": title, "text": r.Text, "branch": r.Branch, "by": r.By})
		},
	})

	var panelBot api.Bot // stays a nil interface without ORCA_BOT
	if bot != nil {
		panelBot = bot
	}

	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = "127.0.0.1:3077" // where b24bridge mcp and the Orca plugin look by default
	}
	srv := &http.Server{
		Addr: addr,
		Handler: (&api.Server{B24: b24, Listener: listener, Token: token, Inbox: in, MCP: mcpHandler, Events: hub, Calendar: calendar, Work: work, Results: results,
			Bot: panelBot, BotName: botName,
			AllowedHosts: splitList(os.Getenv("API_ALLOWED_HOSTS"))}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = srv.Shutdown(sctx)
	}()
	log.Info("http api listening", "addr", addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal("http", err)
	}
}

func fatal(what string, err error) {
	slog.Error(what, "err", err)
	os.Exit(1)
}

func level() slog.Level {
	if os.Getenv("LOG_LEVEL") == "debug" {
		return slog.LevelDebug
	}
	return slog.LevelInfo
}

// forwardEvent reports whether a raw messenger event may go to webhooks:
// no service notices ("task created", "deadline changed"), and with
// INBOX_DIRECT_ONLY nothing that is not known to be a private dialog.
func forwardEvent(ev bitrix.Event, directOnly, skipSystem bool) bool {
	if directOnly && !inbox.IsPrivateDialog(ev.Payload.DialogID) {
		return false
	}
	return !(ev.Payload.System && skipSystem)
}

// webhookEvents: empty = what an agent needs (inbox batches or items, and
// session changes); "*" = every messenger event; otherwise the given list.
func webhookEvents(env, batchWindow string) map[string]bool {
	switch strings.TrimSpace(env) {
	case "*":
		return nil
	case "":
		inboxEvent := "inbox.batch"
		if d, err := time.ParseDuration(batchWindow); err == nil && d <= 0 {
			inboxEvent = "inbox.new"
		}
		return map[string]bool{inboxEvent: true, "session.logged_out": true, "session.restored": true}
	}
	return toSet(splitList(env))
}

func eventNames(m map[string]bool) string {
	if len(m) == 0 {
		return "*"
	}
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func toSet(xs []string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}
