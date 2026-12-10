// Package tasks follows the account's Bitrix24 tasks and reports what
// changed: new tasks, edits (status, deadline, title, people), closures and
// new comments.
//
// Two sources feed it. A poll of tasks.task.list by ACTIVITY_DATE catches
// everything, a bit late. Messages in task chats (comments and the portal's
// own "deadline changed" notices arrive there over the verified im push)
// make it look at that one task right away.
package tasks

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"b24bridge/internal/bitrix"
)

// Change kinds, also the event names ("task." + kind).
const (
	KindCreated = "created" // a task the user works on appeared
	KindUpdated = "updated" // fields changed
	// KindClosed: the task left the active list (completed, declined or
	// deferred); Status says which.
	KindClosed  = "closed"
	KindComment = "comment" // someone wrote in the task chat
)

// Change is one thing that happened to a task.
type Change struct {
	Kind string `json:"kind"`
	Task View   `json:"task"`
	// Fields lists what changed for "updated": status, deadline, title,
	// stage, responsible, accomplices, priority, description. "activity" alone
	// means something happened (usually a comment) that the push did not
	// report, e.g. while it was disconnected.
	Fields []string `json:"fields,omitempty"`
	// Comment is set for "comment": the message that arrived.
	Comment *Comment `json:"comment,omitempty"`
	// StageFrom is the stage the task left, when Fields has "stage"; Task.Stage
	// is where it went. Empty when its name is not known.
	StageFrom string `json:"stage_from,omitempty"`
}

type Comment struct {
	MessageID int64  `json:"message_id"`
	AuthorID  int64  `json:"author_id"`
	Author    string `json:"author,omitempty"`
	Text      string `json:"text"`
	System    bool   `json:"system,omitempty"`
}

// API is what the watcher needs from the Bitrix24 client.
type API interface {
	ListTasks(ctx context.Context, f bitrix.TaskFilter) ([]bitrix.Task, error)
	TaskDetail(ctx context.Context, taskID int64) (bitrix.Task, error)
	TaskURL(userID, taskID int64) string
}

type Watcher struct {
	API API
	Me  func() int64
	// TaskOfDialog maps a group dialog ("chat123") to its task id, 0 if the
	// chat is not a task chat.
	TaskOfDialog func(ctx context.Context, dialogID string) (int64, error)
	Emit         func(Change)
	Log          *slog.Logger
	// Poll is the period of the catch-all list query. Default 2m.
	Poll time.Duration
	// Debounce groups bursts of task chat messages. Default 3s.
	Debounce time.Duration

	mu    sync.Mutex
	own   map[int64]map[string]ownChange // the bridge's writes not yet seen
	quiet map[int64]time.Time            // no bare "activity" until then
	known map[int64]snapshot
	kicks chan kick
	now   func() time.Time
}

type snapshot struct {
	status, stage, deadline, title, responsible, accomplices, priority, description string
	activity                                                                        string
	// stageTitle names stage; it is not compared (a rename is no move).
	stageTitle string
}

type kick struct {
	dialogID string
	comment  Comment
	own      bool // the account's own message
}

// pend is what arrived in one task chat during the debounce window.
type pend struct {
	comment *Comment // the last message from someone else, if any
	others  bool     // anything not from the account (portal notices too)
}

func snap(t bitrix.Task) snapshot {
	acc := make([]string, 0, len(t.Accomplices))
	for _, a := range t.Accomplices {
		acc = append(acc, strconv.FormatInt(a.Int(), 10))
	}
	return snapshot{
		status:      string(t.Status),
		stage:       string(t.StageID),
		deadline:    normTime(t.Deadline),
		title:       t.Title,
		responsible: string(t.ResponsibleID),
		accomplices: joinSorted(acc),
		priority:    string(t.Priority),
		description: normText(t.Description),
		activity:    normTime(t.ActivityDate),
		stageTitle:  t.StageTitle,
	}
}

// normTime makes the same instant compare equal however the portal wrote it
// (tasks.task.list and tasks.task.get may differ in zone or format); text
// that is not RFC 3339 stays as is.
func normTime(s string) string {
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format(time.RFC3339)
	}
	return s
}

func normText(s string) string {
	return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
}

// maxKnown bounds the snapshot map: past it, snapshots of tasks that are not
// on the work list are dropped (they are re-learned if the task comes back).
const maxKnown = 5000

// pruneLocked drops inactive snapshots when the map grew too large.
func (w *Watcher) pruneLocked(keep int64) {
	if len(w.known) <= maxKnown {
		return
	}
	for id, sn := range w.known {
		if id != keep && !activeStatus(sn.status) {
			delete(w.known, id)
		}
	}
}

func diff(a, b snapshot) []string {
	var f []string
	if a.status != b.status {
		f = append(f, "status")
	}
	if a.stage != b.stage {
		f = append(f, "stage")
	}
	if a.deadline != b.deadline {
		f = append(f, "deadline")
	}
	if a.title != b.title {
		f = append(f, "title")
	}
	if a.responsible != b.responsible {
		f = append(f, "responsible")
	}
	if a.accomplices != b.accomplices {
		f = append(f, "accomplices")
	}
	if a.priority != b.priority {
		f = append(f, "priority")
	}
	if a.description != b.description {
		f = append(f, "description")
	}
	return f
}

func (w *Watcher) init() {
	if w.kicks == nil {
		w.kicks = make(chan kick, 256)
	}
	if w.known == nil {
		w.known = map[int64]snapshot{}
	}
	if w.own == nil {
		w.own, w.quiet = map[int64]map[string]ownChange{}, map[int64]time.Time{}
	}
	if w.now == nil {
		w.now = time.Now
	}
	if w.Log == nil {
		w.Log = slog.Default()
	}
}

// seedLimit is how many active tasks Seed loads.
const seedLimit = 500

// Seed loads the current active tasks without reporting them, so the first
// poll does not announce every task as new.
func (w *Watcher) Seed(ctx context.Context) error {
	w.mu.Lock()
	w.init()
	w.mu.Unlock()
	ts, err := w.API.ListTasks(ctx, bitrix.TaskFilter{UserID: w.Me(), ActiveOnly: true, Limit: seedLimit})
	if err != nil {
		return err
	}
	if len(ts) >= seedLimit {
		w.Log.Warn("tasks: more active tasks than the seed limit; the rest will be reported as new when they get activity", "limit", seedLimit)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, t := range ts {
		w.known[t.ID.Int()] = snap(t)
	}
	return nil
}

// Message tells the watcher about a message in some dialog. It never blocks;
// private dialogs are ignored. The account's own messages are not reported,
// but the watcher notes the task's new activity so the poll does not report
// it either.
func (w *Watcher) Message(ev bitrix.Event) {
	if ev.Event != bitrix.EvMessage {
		return
	}
	d := ev.Payload.DialogID
	if _, err := strconv.ParseInt(d, 10, 64); err == nil || d == "" {
		return // private chat
	}
	c := Comment{MessageID: ev.Payload.MessageID, AuthorID: ev.Payload.SenderID, Text: ev.Payload.Text, System: ev.Payload.System}
	if ev.Payload.Sender != nil {
		c.Author = ev.Payload.Sender.Name
	}
	w.mu.Lock()
	w.init()
	ch := w.kicks
	w.mu.Unlock()
	select {
	case ch <- kick{dialogID: d, comment: c, own: ev.Payload.IsFromMe}:
	default:
		w.Log.Warn("tasks: kick queue full, the next poll will catch up", "dialog", d)
	}
}

// Run polls and handles task chat messages until ctx ends.
func (w *Watcher) Run(ctx context.Context) {
	w.mu.Lock()
	w.init()
	kicks := w.kicks
	w.mu.Unlock()
	poll := w.Poll
	if poll <= 0 {
		poll = 2 * time.Minute
	}
	debounce := w.Debounce
	if debounce <= 0 {
		debounce = 3 * time.Second
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	last := w.now()

	pending := map[int64]*pend{}
	var flush <-chan time.Time
	var flushTimer *time.Timer

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			start := w.now()
			// Overlap a little: ACTIVITY_DATE has second precision and the
			// portal clock is not ours.
			if err := w.pollSince(ctx, last.Add(-time.Minute)); err != nil {
				w.Log.Warn("tasks: poll", "err", err)
				continue
			}
			last = start
		case k := <-kicks:
			id, err := w.TaskOfDialog(ctx, k.dialogID)
			if err != nil {
				w.Log.Warn("tasks: resolve dialog", "dialog", k.dialogID, "err", err)
				continue
			}
			if id == 0 {
				continue
			}
			p := pending[id]
			if p == nil {
				p = &pend{}
				pending[id] = p
			}
			if !k.own {
				p.others = true
				if c := k.comment; !c.System {
					p.comment = &c
				}
			}
			if flushTimer == nil {
				flushTimer = time.NewTimer(debounce)
				flush = flushTimer.C
			}
		case <-flush:
			flushTimer, flush = nil, nil
			for id, p := range pending {
				if err := w.check(ctx, id, p.comment, !p.others); err != nil {
					w.Log.Warn("tasks: check", "task_id", id, "err", err)
				}
			}
			pending = map[int64]*pend{}
		}
	}
}

// allRoles makes the poll see tasks that were handed over to someone else
// (the user is only the creator or an auditor now); observe ignores them
// unless they are already known.
var allRoles = []string{"responsible", "accomplice", "auditor", "creator"}

func (w *Watcher) pollSince(ctx context.Context, since time.Time) error {
	ts, err := w.API.ListTasks(ctx, bitrix.TaskFilter{UserID: w.Me(), Roles: allRoles, ActivitySince: since, Limit: 200})
	if err != nil {
		return err
	}
	for _, t := range ts {
		w.observe(t, nil, false)
	}
	return nil
}

// check fetches one task and reports what changed; c is a new comment, if
// any. quiet: only the account wrote, so new activity alone is not news.
func (w *Watcher) check(ctx context.Context, id int64, c *Comment, quiet bool) error {
	t, err := w.API.TaskDetail(ctx, id)
	if errors.Is(err, bitrix.ErrTaskNotFound) {
		return nil // deleted, or not visible to the account any more
	}
	if err != nil {
		return err
	}
	me := w.Me()
	if t.Role(me) == "" && !w.isKnown(id) {
		return nil // a task chat the user is only a member of
	}
	w.observe(t, c, quiet)
	return nil
}

func (w *Watcher) isKnown(id int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.known[id]
	return ok
}

// observe compares t with what was known and emits the changes. A bare
// activity change is reported as "updated" with fields ["activity"] unless a
// comment explains it (c) or it is the account's own (quiet).
func (w *Watcher) observe(t bitrix.Task, c *Comment, quiet bool) {
	id := t.ID.Int()
	now := snap(t)
	w.mu.Lock()
	w.init()
	prev, seen := w.known[id]
	w.known[id] = now
	w.pruneLocked(id)
	var fields []string
	var echo bool
	if seen {
		fields, echo = w.withoutOwnLocked(id, diff(prev, now), now)
	}
	w.mu.Unlock()

	base := Change{Task: ViewOf(t, w.Me(), w.API.TaskURL(w.Me(), id))}
	if slices.Contains(fields, "stage") {
		base.StageFrom = prev.stageTitle
	}
	emit := func(kind string, fields []string, c *Comment) {
		ch := base
		ch.Kind, ch.Fields, ch.Comment = kind, fields, c
		if w.Emit != nil {
			w.Emit(ch)
		}
	}
	switch {
	case !seen:
		if !t.Active() || t.Role(w.Me()) == "" {
			return // closed or deferred, or a task the user only creates or audits: not new work
		}
		emit(KindCreated, nil, nil)
	default:
		switch {
		case len(fields) > 0:
			if !t.Active() && slices.Contains(fields, "status") && activeStatus(prev.status) {
				emit(KindClosed, fields, nil)
			} else {
				emit(KindUpdated, fields, nil)
			}
		case c == nil && !quiet && !echo && prev.activity != now.activity && t.Active():
			emit(KindUpdated, []string{"activity"}, nil)
		}
	}
	if c != nil {
		emit(KindComment, nil, c)
	}
}

func activeStatus(s string) bool {
	n, _ := strconv.ParseInt(s, 10, 64)
	return bitrix.ActiveStatus(n)
}

func joinSorted(xs []string) string {
	slices.Sort(xs)
	return strings.Join(xs, ",")
}
