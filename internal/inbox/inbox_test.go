package inbox

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"b24bridge/internal/bitrix"
)

const me = 54

type sent struct{ dialog, text string }

type fakePortal struct {
	mu      sync.Mutex
	sent    []sent
	dialogs map[string]bitrix.DialogInfo
	tasks   map[int64]bitrix.Task
	hist    map[string]bitrix.History
	unread  []bitrix.RecentItem
	failTo  string
	refs    map[string]map[int64]bitrix.ReplyRef
	byIDErr error
	lookups int
	refsFor []string // dialogs ReplyRefs was asked about
}

func (f *fakePortal) ReplyRefs(_ context.Context, d string, _ int) (map[int64]bitrix.ReplyRef, error) {
	f.refsFor = append(f.refsFor, d)
	return f.refs[d], nil
}
func (f *fakePortal) MessageByID(_ context.Context, d string, id int64) (bitrix.HistoryMessage, bool, error) {
	f.lookups++
	if f.byIDErr != nil {
		return bitrix.HistoryMessage{}, false, f.byIDErr
	}
	for _, m := range f.hist[d].Messages {
		if m.ID == id {
			return m, true, nil
		}
	}
	return bitrix.HistoryMessage{}, false, nil
}

func (f *fakePortal) DialogInfo(_ context.Context, d string) (bitrix.DialogInfo, error) {
	return f.dialogs[d], nil
}
func (f *fakePortal) TaskGet(_ context.Context, id int64) (bitrix.Task, error) {
	return f.tasks[id], nil
}
func (f *fakePortal) SendMessage(_ context.Context, d, t string) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d == f.failTo {
		return 0, fmt.Errorf("boom")
	}
	f.sent = append(f.sent, sent{d, t})
	return int64(1000 + len(f.sent)), nil
}
func (f *fakePortal) DialogHistory(_ context.Context, d string, _ int) (bitrix.History, error) {
	return f.hist[d], nil
}
func (f *fakePortal) MyActiveTasks(_ context.Context, uid int64, _ time.Time) ([]bitrix.Task, error) {
	var out []bitrix.Task
	for _, t := range f.tasks {
		if t.Role(uid) != "" {
			out = append(out, t)
		}
	}
	return out, nil
}
func (f *fakePortal) RecentChats(context.Context, int) ([]bitrix.RecentItem, error) {
	return f.unread, nil
}

func (f *fakePortal) sentTo(d string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, s := range f.sent {
		if s.dialog == d {
			out = append(out, s.text)
		}
	}
	return out
}

func newTest(t *testing.T) (*Inbox, *fakePortal) {
	t.Helper()
	st, err := Open(t.TempDir() + "/inbox.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	fp := &fakePortal{
		dialogs: map[string]bitrix.DialogInfo{
			"chat100":  {Name: "Общий", Type: "chat"},
			"chat5986": {Name: "Задача", Type: "tasksTask", EntityType: "TASKS_TASK", EntityID: "5314"},
			"chat7000": {Name: "Чужая задача", Type: "tasksTask", EntityType: "TASKS_TASK", EntityID: "7000"},
			"chat7100": {Name: "Соисполнитель", Type: "tasksTask", EntityType: "TASKS_TASK", EntityID: "7100"},
		},
		tasks: map[int64]bitrix.Task{
			5314: {ID: "5314", Title: "Отчёт", ResponsibleID: "54", Accomplices: []bitrix.ID{"20"}, ChatID: "5986"},
			7000: {ID: "7000", Title: "Не моя", ResponsibleID: "20", ChatID: "7000"},
			7100: {ID: "7100", Title: "Помогаю", ResponsibleID: "20", Accomplices: []bitrix.ID{"54"}, ChatID: "7100"},
		},
		hist: map[string]bitrix.History{},
	}
	in := New(st, fp, func() int64 { return me })
	return in, fp
}

func msg(id int64, dialog string, sender int64, text string) bitrix.Event {
	return bitrix.Event{Event: bitrix.EvMessage, Payload: bitrix.Payload{
		MessageID: id, DialogID: dialog, SenderID: sender, Text: text, IsFromMe: sender == me,
		Sender: &bitrix.UserBrief{ID: sender, Name: fmt.Sprintf("User%d", sender)},
	}}
}

func labelsOf(t *testing.T, in *Inbox) map[int64]string {
	items, err := in.Store.List(context.Background(), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int64]string{}
	for _, it := range items {
		out[it.MessageID] = strings.Join(it.Labels, ",")
	}
	return out
}

func TestClassification(t *testing.T) {
	in, _ := newTest(t)
	ctx := context.Background()
	for _, ev := range []bitrix.Event{
		msg(1, "88", 88, "привет"),                                // direct
		msg(2, "chat100", 88, "всем привет"),                      // group noise
		msg(3, "chat100", 88, "[USER=54]Иван[/USER], глянь"),      // mention
		msg(4, "chat100", 88, "[USER=540]Другой[/USER]"),          // not me
		msg(5, "chat5986", 20, "готово?"),                         // my task (responsible)
		msg(6, "chat7000", 88, "в чужой задаче"),                  // not my task
		msg(7, "chat7100", 20, "нужна помощь"),                    // accomplice
		msg(8, "chat7000", 88, "[user=54]Иван[/user] подключись"), // mention in foreign task
		msg(9, "88", me, "мой ответ"),                             // mine
		msg(10, "54", 88, "self chat"),                            // self chat is never inbox
	} {
		if err := in.Handle(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	got := labelsOf(t, in)
	want := map[int64]string{1: "direct", 3: "mention", 5: "task_responsible", 7: "task_accomplice", 8: "mention"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("labels\n got %v\nwant %v", got, want)
	}
	// My reply in dialog 88 (message 9) closed item 1.
	items, _ := in.Store.List(ctx, "new", 100)
	for _, it := range items {
		if it.MessageID == 1 {
			t.Fatal("direct message should be done after my reply")
		}
	}
	// Duplicate push is ignored.
	_ = in.Handle(ctx, msg(5, "chat5986", 20, "готово?"))
	if len(labelsOf(t, in)) != 5 {
		t.Fatal("duplicate stored")
	}
}

func TestSystemMessagesInTaskChats(t *testing.T) {
	in, _ := newTest(t)
	ev := msg(1, "chat5986", 0, "Задача просрочена")
	ev.Payload.System = true
	_ = in.Handle(context.Background(), ev)
	if len(labelsOf(t, in)) != 0 {
		t.Fatal("system message stored by default")
	}
	in.Filter.IncludeSystem = true
	ev.Payload.MessageID = 2
	_ = in.Handle(context.Background(), ev)
	if labelsOf(t, in)[2] != "task_responsible" {
		t.Fatal("system message should be kept with IncludeSystem")
	}
}

func TestDraftApprovalFlow(t *testing.T) {
	in, fp := newTest(t)
	ctx := context.Background()
	_ = in.Handle(ctx, msg(1, "88", 88, "когда созвон?"))
	items, _ := in.Store.List(ctx, "new", 10)

	d, err := in.ProposeReply(ctx, "88", "Давай в 15:00", items[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	ask := fp.sentTo("54")
	if len(ask) != 1 || !strings.Contains(ask[0], fmt.Sprintf("Черновик #%d", d.ID)) || !strings.Contains(ask[0], "когда созвон?") || !strings.Contains(ask[0], "Давай в 15:00") {
		t.Fatalf("self-chat prompt: %q", ask)
	}
	// The bridge's own prompt comes back as my message in the self chat: no-op.
	_ = in.Handle(ctx, msg(500, "54", me, ask[0]))
	if len(fp.sentTo("88")) != 0 {
		t.Fatal("prompt echo must not send")
	}

	_ = in.Handle(ctx, msg(501, "54", me, fmt.Sprintf("ок %d", d.ID)))
	if got := fp.sentTo("88"); len(got) != 1 || got[0] != "Давай в 15:00" {
		t.Fatalf("sent to 88: %v", got)
	}
	_ = in.Handle(ctx, msg(502, "54", me, fmt.Sprintf("OK #%d", d.ID))) // double approval
	if len(fp.sentTo("88")) != 1 {
		t.Fatal("draft sent twice")
	}
	if n, _ := in.Store.CountNew(ctx); n != 0 {
		t.Fatalf("inbox item should be done, %d new", n)
	}
	got, _ := in.Store.GetDraft(ctx, d.ID)
	if got.Status != "sent" || got.SentMessageID == 0 {
		t.Fatalf("draft %+v", got)
	}
}

func TestDraftEditRejectAndFailure(t *testing.T) {
	in, fp := newTest(t)
	ctx := context.Background()
	d1, _ := in.ProposeReply(ctx, "88", "черновик", 0)
	_ = in.Handle(ctx, msg(1, "54", me, fmt.Sprintf("%d: исправленный\nтекст", d1.ID)))
	if got := fp.sentTo("88"); len(got) != 1 || got[0] != "исправленный\nтекст" {
		t.Fatalf("edited send: %v", got)
	}

	d2, _ := in.ProposeReply(ctx, "88", "не надо", 0)
	_ = in.Handle(ctx, msg(2, "54", me, fmt.Sprintf("нет %d", d2.ID)))
	if len(fp.sentTo("88")) != 1 {
		t.Fatal("rejected draft was sent")
	}
	if g, _ := in.Store.GetDraft(ctx, d2.ID); g.Status != "rejected" {
		t.Fatalf("status %s", g.Status)
	}

	fp.failTo = "99"
	d3, _ := in.ProposeReply(ctx, "99", "упадёт", 0)
	_ = in.Handle(ctx, msg(3, "54", me, fmt.Sprintf("ок %d", d3.ID)))
	if g, _ := in.Store.GetDraft(ctx, d3.ID); g.Status != "failed" || g.Note == "" {
		t.Fatalf("draft %+v", g)
	}

	if _, err := in.ProposeReply(ctx, "54", "self", 0); err == nil {
		t.Fatal("drafts to the self chat must be refused")
	}
}

func TestBackfill(t *testing.T) {
	in, fp := newTest(t)
	now := time.Now()
	ts := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	fp.unread = []bitrix.RecentItem{{ID: "88", Counter: 2}}
	fp.hist["88"] = bitrix.History{Users: []bitrix.HistoryUser{{ID: "88", Name: "Коллега"}}, Messages: []bitrix.HistoryMessage{
		{ID: 14, AuthorID: 88, Date: ts(time.Minute), Text: "ау"},
		{ID: 13, AuthorID: 88, Date: ts(2 * time.Minute), Text: "вопрос"},
		{ID: 12, AuthorID: me, Date: ts(time.Hour), Text: "мой ответ"},
		{ID: 11, AuthorID: 88, Date: ts(2 * time.Hour), Text: "старое, я уже ответил"},
	}}
	fp.hist["chat7100"] = bitrix.History{ChatID: "7100", Messages: []bitrix.HistoryMessage{
		{ID: 21, AuthorID: 20, Date: ts(time.Minute), Text: "нужна помощь"},
		{ID: 20, AuthorID: 20, Date: ts(72 * time.Hour), Text: "давно"},
	}}
	if err := in.Backfill(context.Background(), now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := labelsOf(t, in)
	want := map[int64]string{13: "direct", 14: "direct", 21: "task_accomplice"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("backfill\n got %v\nwant %v", got, want)
	}
	items, _ := in.Store.List(context.Background(), "new", 10)
	for _, it := range items {
		if it.MessageID == 13 && it.SenderName != "Коллега" {
			t.Fatalf("sender name %q", it.SenderName)
		}
		if it.MessageID == 21 && it.TaskTitle != "Помогаю" {
			t.Fatalf("task title %q", it.TaskTitle)
		}
	}
}

func TestPlainText(t *testing.T) {
	got := PlainText("[USER=54]Иван Петров[/USER], [b]срочно[/b] см. [URL=https://x]ссылку[/URL]")
	if got != "@Иван Петров, срочно см. ссылку" {
		t.Fatalf("%q", got)
	}
}

func TestAttachments(t *testing.T) {
	if !hasFiles([]byte(`{"FILE_ID":["123"]}`)) || !hasFiles([]byte(`{"FILE_ID":[45]}`)) || hasFiles([]byte(`{"FILE_ID":[]}`)) {
		t.Fatal("hasFiles")
	}
	if withAttachment("", true) != "[вложение]" || withAttachment("см.", true) != "см. [+вложение]" || withAttachment("x", false) != "x" {
		t.Fatal("withAttachment")
	}
}

// Service messages as seen in real task chats (2026-11-20): author 0, and
// often a mention of the user. None of them may reach the agent by default.
func TestTaskServiceMessagesIgnored(t *testing.T) {
	in, _ := newTest(t)
	ctx := context.Background()
	for i, text := range []string{
		"[USER=20]Иван[/USER] создал [URL=/workgroups/group/30/tasks/task/view/5314/]задачу[/URL]",
		"[USER=20]Иван[/USER] изменил исполнителя на [USER=54]Пётр[/USER]",
		"[USER=20]Иван[/USER] добавил соисполнителя [USER=54]Пётр[/USER]",
		"[USER=54]Пётр[/USER], задача просрочена",
		"[USER=86]Анна[/USER] изменил стадию на ПАУЗА",
	} {
		ev := msg(int64(100+i), "chat5986", 0, text)
		ev.Payload.System = true
		if err := in.Handle(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	if got := labelsOf(t, in); len(got) != 0 {
		t.Fatalf("service messages reached the inbox: %v", got)
	}
}

func TestFilterBotsSendersText(t *testing.T) {
	in, _ := newTest(t)
	ctx := context.Background()
	f, err := ParseFilter(false, true, "77, 78", `^напоминание:`)
	if err != nil {
		t.Fatal(err)
	}
	in.Filter = f

	bot := msg(1, "300", 300, "Ваш отчёт готов")
	bot.Payload.Sender.Bot = true
	_ = in.Handle(ctx, bot)                                       // bot in a private chat
	_ = in.Handle(ctx, msg(2, "77", 77, "привет"))                // ignored sender
	_ = in.Handle(ctx, msg(3, "88", 88, "Напоминание: планёрка")) // ignored text, any case
	_ = in.Handle(ctx, msg(4, "88", 88, "а напоминание где?"))    // regex anchored: kept
	got := labelsOf(t, in)
	if fmt.Sprint(got) != "map[4:direct]" {
		t.Fatalf("got %v", got)
	}

	if _, err := ParseFilter(false, true, "x", ""); err == nil {
		t.Fatal("bad sender id must fail")
	}
	if _, err := ParseFilter(false, true, "", "("); err == nil {
		t.Fatal("bad regexp must fail")
	}
}

func TestBackfillSkipsBots(t *testing.T) {
	in, fp := newTest(t)
	in.Filter.IgnoreBots = true
	now := time.Now().Format(time.RFC3339)
	fp.unread = []bitrix.RecentItem{{ID: "300", Counter: 1}}
	fp.hist["300"] = bitrix.History{
		Users:    []bitrix.HistoryUser{{ID: "300", Name: "CRM-бот", Bot: true}},
		Messages: []bitrix.HistoryMessage{{ID: 1, AuthorID: 300, Date: now, Text: "Новый лид"}},
	}
	_ = in.Backfill(context.Background(), time.Now().Add(-time.Hour))
	if got := labelsOf(t, in); len(got) != 0 {
		t.Fatalf("bot message in inbox: %v", got)
	}
}

func TestInboxDBIsPrivate(t *testing.T) {
	path := t.TempDir() + "/inbox.db"
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestRecoverSending(t *testing.T) {
	in, fp := newTest(t)
	ctx := context.Background()
	d1, _ := in.ProposeReply(ctx, "88", "Готово, проверь", 0)
	d2, _ := in.ProposeReply(ctx, "99", "Не дошло", 0)
	for _, id := range []int64{d1.ID, d2.ID} {
		if ok, _ := in.Store.MoveDraft(ctx, id, "pending", "sending", "", "", 0); !ok {
			t.Fatal("setup")
		}
	}
	// The crash happened after Bitrix accepted d1 but before bookkeeping.
	fp.hist["88"] = bitrix.History{Messages: []bitrix.HistoryMessage{
		{ID: 777, AuthorID: me, Date: time.Now().Format(time.RFC3339), Text: "Готово, проверь"},
	}}
	before := len(fp.sentTo("54"))
	if err := in.RecoverSending(ctx); err != nil {
		t.Fatal(err)
	}
	if g, _ := in.Store.GetDraft(ctx, d1.ID); g.Status != "sent" || g.SentMessageID != 777 {
		t.Fatalf("d1 %+v", g)
	}
	if g, _ := in.Store.GetDraft(ctx, d2.ID); g.Status != "failed" {
		t.Fatalf("d2 %+v", g)
	}
	if len(fp.sentTo("88"))+len(fp.sentTo("99")) != 0 {
		t.Fatal("recovery must never resend")
	}
	if len(fp.sentTo("54")) != before+1 {
		t.Fatal("user should be told about the failed draft")
	}
}

func TestEditKeepsFormatting(t *testing.T) {
	in, fp := newTest(t)
	ctx := context.Background()
	d, _ := in.ProposeReply(ctx, "88", "черновик", 0)
	_ = in.Handle(ctx, msg(1, "54", me, fmt.Sprintf("%d: [b]важно[/b] &amp; срочно", d.ID)))
	if got := fp.sentTo("88"); len(got) != 1 || got[0] != "[b]важно[/b] & срочно" {
		t.Fatalf("sent %q", got)
	}
}

func TestResolverCacheBounded(t *testing.T) {
	r := &Resolver{}
	for i := 0; i < maxCache+10; i++ {
		r.Put(fmt.Sprintf("chat%d", i), ChatMeta{})
	}
	if n := r.size(); n > maxCache {
		t.Fatalf("cache grew to %d", n)
	}
}

func TestRunQueue(t *testing.T) {
	in, _ := newTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go in.Run(ctx)
	in.Enqueue(bitrix.Event{Event: bitrix.EvChatPresence, Payload: bitrix.Payload{DialogID: "88", UserID: 88}}) // ignored
	in.Enqueue(msg(1, "88", 88, "привет"))
	deadline := time.After(2 * time.Second)
	for {
		if n, _ := in.Store.CountNew(ctx); n == 1 {
			return
		}
		select {
		case <-deadline:
			t.Fatal("queued message not processed")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestSameText(t *testing.T) {
	if !sameText("Ссылка: [URL=https://x.ru]https://x.ru[/URL] &amp; всё", "Ссылка: https://x.ru & всё") {
		t.Fatal("auto-linked text should match the draft")
	}
	if sameText("другой текст", "Ссылка") {
		t.Fatal("different texts matched")
	}
}

func reply(id int64, dialog string, sender, to int64) bitrix.Event {
	ev := msg(id, dialog, sender, "да, давай")
	ev.Payload.ReplyTo = &bitrix.ReplyRef{ID: to}
	return ev
}

// A reply to my message in a group chat has no mention: it must still arrive.
func TestRepliesToMe(t *testing.T) {
	in, fp := newTest(t)
	ctx := context.Background()
	fp.hist["chat100"] = bitrix.History{Messages: []bitrix.HistoryMessage{
		{ID: 10, AuthorID: me, Text: "созвон в [b]15:00[/b]?"}, {ID: 11, AuthorID: 88, Text: "чужое"},
	}}
	_ = in.Handle(ctx, reply(20, "chat100", 88, 10)) // to me, target looked up
	_ = in.Handle(ctx, reply(21, "chat100", 20, 11)) // to somebody else
	_ = in.Handle(ctx, reply(22, "chat100", 20, 99)) // target deleted
	known := reply(23, "chat7000", 20, 5)            // target came with the push
	known.Payload.ReplyTo.AuthorID, known.Payload.ReplyTo.Text = me, "мой текст"
	before := fp.lookups
	_ = in.Handle(ctx, known)
	if fp.lookups != before {
		t.Fatal("no lookup needed when the push carries the target")
	}
	bot := reply(24, "chat100", 300, 10)
	bot.Payload.Sender.Bot = true
	in.Filter.IgnoreBots = true
	_ = in.Handle(ctx, bot)

	if got := fmt.Sprint(labelsOf(t, in)); got != "map[20:reply 23:reply]" {
		t.Fatalf("labels %s", got)
	}
	items, _ := in.Store.List(ctx, "new", 10)
	if items[0].ReplyToID != 10 || items[0].ReplyToText != "созвон в 15:00?" {
		t.Fatalf("reply context: %+v", items[0])
	}
}

// When the target cannot be loaded, notify rather than lose the answer.
func TestReplyLookupFailureStillNotifies(t *testing.T) {
	in, fp := newTest(t)
	in.retryDelay = time.Millisecond
	fp.byIDErr = fmt.Errorf("timeout")
	_ = in.Handle(context.Background(), reply(20, "chat100", 88, 10))
	if got := fmt.Sprint(labelsOf(t, in)); got != "map[20:reply]" || fp.lookups != 3 {
		t.Fatalf("labels %s after %d lookups", got, fp.lookups)
	}
	// Throttling is temporary too.
	fp.byIDErr = &bitrix.APIError{Status: 503, Code: "QUERY_LIMIT_EXCEEDED"}
	_ = in.Handle(context.Background(), reply(21, "chat100", 88, 10))
	// A refusal is final: no retries and no noise from strangers' replies.
	fp.lookups, fp.byIDErr = 0, &bitrix.APIError{Status: 400, Code: "ACCESS_ERROR"}
	_ = in.Handle(context.Background(), reply(22, "chat100", 88, 10))
	if got := fmt.Sprint(labelsOf(t, in)); got != "map[20:reply 21:reply]" || fp.lookups != 1 {
		t.Fatalf("labels %s after %d lookups", got, fp.lookups)
	}
}

func TestBackfillFindsReplies(t *testing.T) {
	in, fp := newTest(t)
	now := time.Now().Format(time.RFC3339)
	fp.unread = []bitrix.RecentItem{{ID: "chat100", Counter: 2}}
	fp.hist["chat100"] = bitrix.History{Messages: []bitrix.HistoryMessage{
		{ID: 31, AuthorID: 20, Date: now, Text: "не вам"}, {ID: 30, AuthorID: 88, Date: now, Text: "ок"}, {ID: 10, AuthorID: me, Date: now, Text: "готово?"},
	}}
	fp.refs = map[string]map[int64]bitrix.ReplyRef{"chat100": {
		30: {ID: 10, AuthorID: me, Text: "готово?"}, 31: {ID: 30, AuthorID: 88},
	}}
	if err := in.Backfill(context.Background(), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(labelsOf(t, in)); got != "map[30:reply]" {
		t.Fatalf("labels %s", got)
	}
}

func newIDs(t *testing.T, in *Inbox) string {
	t.Helper()
	items, err := in.Store.List(context.Background(), "new", 100)
	if err != nil {
		t.Fatal(err)
	}
	ids := []int64{}
	for _, it := range items {
		ids = append(ids, it.MessageID)
	}
	return fmt.Sprint(ids)
}

// Writing something in a group must not swallow other people's answers.
func TestOwnGroupMessageKeepsPersonalItems(t *testing.T) {
	in, fp := newTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Batch, 2)
	in.EnableBatching(ctx, 60*time.Millisecond, time.Second, func(b Batch) error { got <- b; return nil })
	fp.hist["chat100"] = bitrix.History{Messages: []bitrix.HistoryMessage{{ID: 10, AuthorID: me, Text: "q"}}}
	_ = in.Handle(ctx, reply(20, "chat100", 88, 10))
	_ = in.Handle(ctx, msg(21, "chat100", 20, "[USER=54]я[/USER] глянь"))
	_ = in.Handle(ctx, msg(22, "chat100", me, "всем привет"))
	select {
	case b := <-got:
		if len(b.Items) != 2 {
			t.Fatalf("batch %+v", b)
		}
	case <-time.After(time.Second):
		t.Fatal("notification lost")
	}
	// Quoting one of them answers that one only.
	_ = in.Handle(ctx, reply(23, "chat100", me, 20))
	if ids := newIDs(t, in); ids != "[21]" {
		t.Fatalf("new %s", ids)
	}
}

// Task chat talk that is not addressed to me is still closed by my message.
func TestOwnTaskChatMessageClosesTalk(t *testing.T) {
	in, _ := newTest(t)
	ctx := context.Background()
	_ = in.Handle(ctx, msg(1, "chat5986", 20, "готово?"))
	_ = in.Handle(ctx, msg(2, "chat5986", 88, "[USER=54]я[/USER], срок?"))
	_ = in.Handle(ctx, msg(3, "chat5986", me, "да"))
	if ids := newIDs(t, in); ids != "[2]" {
		t.Fatalf("new %s", ids)
	}
}

func TestApprovedGroupDraftClosesSendersBurst(t *testing.T) {
	in, _ := newTest(t)
	ctx := context.Background()
	for id, sender := range map[int64]int64{1: 88, 2: 88, 3: 20, 4: 88} {
		_ = in.Handle(ctx, msg(id, "chat100", sender, "[USER=54]я[/USER]"))
	}
	it, _, _ := in.Store.ByMessage(ctx, 2)
	d, _ := in.ProposeReply(ctx, "chat100", "ответ", it.ID)
	if err := in.Approve(ctx, d.ID, ""); err != nil {
		t.Fatal(err)
	}
	items, _ := in.Store.List(ctx, "new", 10)
	left := map[int64]bool{}
	for _, it := range items {
		left[it.MessageID] = true
	}
	if len(left) != 2 || !left[3] || !left[4] {
		t.Fatalf("left %v, want the other sender's 3 and the later 4", left)
	}
}

func TestEditAndDelete(t *testing.T) {
	in, _ := newTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Batch, 4)
	in.EnableBatching(ctx, 30*time.Millisecond, time.Second, func(b Batch) error { got <- b; return nil })
	go in.Run(ctx)
	in.Enqueue(msg(1, "88", 88, "встреча в 15"))
	if b := nextBatch(t, got); b.Text != "User88: встреча в 15" {
		t.Fatalf("%q", b.Text)
	}
	e := msg(1, "88", 88, "встреча в 15")
	e.Event = bitrix.EvMessageEdited
	in.Enqueue(e) // only a link preview changed: nothing to report
	e.Payload.Text = "встреча в [b]17[/b]"
	in.Enqueue(e)
	b := nextBatch(t, got)
	if len(b.Items) != 1 || !b.Items[0].Edited || b.Text != "User88: (исправлено) встреча в 17" {
		t.Fatalf("edited batch %+v", b)
	}
	in.Enqueue(msg(2, "88", 88, "ещё"))
	d := bitrix.Event{Event: bitrix.EvMessageDeleted, Payload: bitrix.Payload{DialogID: "88", MessageIDs: []int64{1, 2}}}
	in.Enqueue(d)
	select {
	case b := <-got:
		t.Fatalf("deleted message delivered: %+v", b)
	case <-time.After(200 * time.Millisecond):
	}
	if ids := newIDs(t, in); ids != "[]" {
		t.Fatalf("new %s", ids)
	}
	// Edits of messages that are done or unknown change nothing.
	e.Payload.Text = "снова"
	_ = in.Handle(ctx, e)
	e.Payload.MessageID = 777
	if err := in.Handle(ctx, e); err != nil {
		t.Fatal(err)
	}
	if ids := newIDs(t, in); ids != "[]" {
		t.Fatalf("new %s", ids)
	}
}

func TestBackfillGroups(t *testing.T) {
	in, fp := newTest(t)
	now := time.Now().Format(time.RFC3339)
	old := time.Now().Add(-48 * time.Hour).Format(time.RFC3339)
	recent := func(id string, counter int, date string) bitrix.RecentItem {
		r := bitrix.RecentItem{ID: bitrix.ID(id), Counter: counter}
		r.Message.Date = date
		return r
	}
	fp.unread = []bitrix.RecentItem{
		recent("chat100", 0, now), // already read on the phone
		recent("chat200", 0, old), // nothing since
		recent("chat300", 1, now), // unread, but only my own and old messages
		recent("88", 0, now),      // read private chat: not reported again
	}
	fp.hist["chat100"] = bitrix.History{Messages: []bitrix.HistoryMessage{
		{ID: 34, AuthorID: me, Date: now, Text: "другое"},
		{ID: 33, AuthorID: 20, Date: now, Text: "болтовня"},
		{ID: 31, AuthorID: 20, Date: now, Text: "на это я ответил цитатой"},
		{ID: 30, AuthorID: 88, Date: now, Text: "ответ"},
		{ID: 10, AuthorID: me, Date: now, Text: "q"},
	}}
	fp.refs = map[string]map[int64]bitrix.ReplyRef{"chat100": {
		30: {ID: 10, AuthorID: me}, 31: {ID: 10, AuthorID: me}, 34: {ID: 31, AuthorID: 20},
	}}
	fp.hist["chat300"] = bitrix.History{Messages: []bitrix.HistoryMessage{
		{ID: 41, AuthorID: me, Date: now, Text: "x"}, {ID: 40, AuthorID: 20, Date: old, Text: "y"}}}
	fp.hist["88"] = bitrix.History{Messages: []bitrix.HistoryMessage{{ID: 50, AuthorID: 88, Date: now, Text: "спасибо"}}}
	for i := 0; i < 2; i++ { // a second run adds nothing
		if err := in.Backfill(context.Background(), time.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if got := fmt.Sprint(labelsOf(t, in)); got != "map[30:reply]" {
		t.Fatalf("labels %s", got)
	}
	for _, d := range fp.refsFor {
		if d != "chat100" {
			t.Fatalf("needless request for %s (%v)", d, fp.refsFor)
		}
	}
}

func TestBatchTextShowsWhatWasAnswered(t *testing.T) {
	b := MakeBatch([]Item{
		{SenderName: "Анна", Text: "да, давай", ReplyToText: "созвон в 15?"}, {SenderName: "Анна", Text: "и ещё"}})
	if b.Text != "Анна: (в ответ на «созвон в 15?») да, давай\nи ещё" {
		t.Fatalf("%q", b.Text)
	}
}

func TestOldDatabaseIsUpgraded(t *testing.T) {
	path := t.TempDir() + "/old.db"
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE items (id INTEGER PRIMARY KEY AUTOINCREMENT, message_id INTEGER NOT NULL UNIQUE,
 dialog_id TEXT NOT NULL, chat_id INTEGER, sender_id INTEGER, sender_name TEXT, text TEXT, date TEXT, labels TEXT,
 chat_title TEXT, task_id INTEGER, task_title TEXT, status TEXT NOT NULL DEFAULT 'new', created_at TEXT NOT NULL, done_at TEXT);
INSERT INTO items (message_id, dialog_id, sender_id, text, date, labels, created_at) VALUES (1,'88',88,'x','d','direct','c')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	for i := 0; i < 2; i++ {
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		it, ok, err := st.ByMessage(context.Background(), 1)
		if err != nil || !ok || it.Text != "x" || it.ReplyToID != 0 || it.Edited || it.Batched {
			t.Fatalf("%+v %v %v", it, ok, err)
		}
		st.Close()
	}
}

// nextBatch fails instead of hanging when no batch comes.
func nextBatch(t *testing.T, ch <-chan Batch) Batch {
	t.Helper()
	select {
	case b := <-ch:
		return b
	case <-time.After(2 * time.Second):
		t.Fatal("no batch")
		return Batch{}
	}
}
