package tasks

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"b24bridge/internal/bitrix"
)

const me = 54

type fakeAPI struct {
	mu    sync.Mutex
	tasks map[int64]bitrix.Task
	lists []bitrix.TaskFilter
}

func (f *fakeAPI) ListTasks(_ context.Context, flt bitrix.TaskFilter) ([]bitrix.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists = append(f.lists, flt)
	var out []bitrix.Task
	for _, t := range f.tasks {
		role := t.Role(me)
		if len(flt.Roles) > 0 {
			role = t.MyRole(me) // the real portal lists tasks by the asked roles
		}
		if role == "" || (flt.ActiveOnly && t.Closed()) {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

func (f *fakeAPI) TaskDetail(_ context.Context, id int64) (bitrix.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return t, bitrix.ErrTaskNotFound
	}
	return t, nil
}

func (f *fakeAPI) TaskURL(u, id int64) string { return fmt.Sprintf("https://p/u/%d/t/%d/", u, id) }

func (f *fakeAPI) set(t bitrix.Task) {
	f.mu.Lock()
	f.tasks[t.ID.Int()] = t
	f.mu.Unlock()
}

func task(id int64, status, responsible int64, title string) bitrix.Task {
	return bitrix.Task{
		ID: bitrix.ID(fmt.Sprint(id)), Title: title, Status: bitrix.ID(fmt.Sprint(status)),
		ResponsibleID: bitrix.ID(fmt.Sprint(responsible)), ChatID: bitrix.ID(fmt.Sprint(id * 10)),
	}
}

type recorder struct {
	mu  sync.Mutex
	got []Change
}

func (r *recorder) emit(c Change) {
	r.mu.Lock()
	r.got = append(r.got, c)
	r.mu.Unlock()
}

func (r *recorder) kinds() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, c := range r.got {
		out = append(out, fmt.Sprintf("%s:%d", c.Kind, c.Task.ID))
	}
	return out
}

func newWatcher(api *fakeAPI, rec *recorder) *Watcher {
	return &Watcher{
		API: api, Me: func() int64 { return me }, Emit: rec.emit,
		TaskOfDialog: func(_ context.Context, d string) (int64, error) {
			var chat int64
			if _, err := fmt.Sscanf(d, "chat%d", &chat); err != nil || chat%10 != 0 {
				return 0, nil
			}
			return chat / 10, nil
		},
	}
}

func TestPollReportsCreatedUpdatedClosed(t *testing.T) {
	api := &fakeAPI{tasks: map[int64]bitrix.Task{1: task(1, 2, me, "old")}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	if err := w.Seed(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if err := w.pollSince(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rec.kinds(); len(got) != 0 {
		t.Fatalf("seeded task reported again: %v", got)
	}

	api.set(task(2, 2, me, "new one"))
	api.set(task(3, 2, 99, "someone else's"))
	upd := task(1, 3, me, "old")
	upd.Deadline = "2026-12-01T18:00:00+03:00"
	api.set(upd)
	if err := w.pollSince(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	got := rec.kinds()
	slices.Sort(got)
	if want := []string{"created:2", "updated:1"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for _, c := range rec.got {
		if c.Kind == KindUpdated && !slices.Equal(c.Fields, []string{"status", "deadline"}) {
			t.Fatalf("fields %v", c.Fields)
		}
		if c.Kind == KindUpdated && c.Task.Status != "in_progress" {
			t.Fatalf("status %q", c.Task.Status)
		}
	}

	rec.got = nil
	api.set(task(2, 5, me, "new one"))
	if err := w.pollSince(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rec.kinds(); !slices.Equal(got, []string{"closed:2"}) {
		t.Fatalf("got %v", got)
	}

	// Nothing changed: nothing reported.
	rec.got = nil
	if err := w.pollSince(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rec.kinds(); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestClosedTaskSeenFirstIsNotNew(t *testing.T) {
	api := &fakeAPI{tasks: map[int64]bitrix.Task{}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	_ = w.Seed(context.Background())
	api.set(task(7, 5, me, "done long ago"))
	_ = w.pollSince(context.Background(), time.Now())
	if got := rec.kinds(); len(got) != 0 {
		t.Fatalf("got %v", got)
	}
}

func TestTaskChatMessages(t *testing.T) {
	api := &fakeAPI{tasks: map[int64]bitrix.Task{1: task(1, 2, me, "a"), 4: task(4, 2, 99, "not mine")}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	w.Poll, w.Debounce = time.Hour, 20*time.Millisecond
	_ = w.Seed(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	msg := func(dialog string, from int64, text string, system, mine bool) {
		w.Message(bitrix.Event{Event: bitrix.EvMessage, Payload: bitrix.Payload{
			DialogID: dialog, SenderID: from, Text: text, System: system, IsFromMe: mine, MessageID: 100,
			Sender: &bitrix.UserBrief{ID: from, Name: "Иван"},
		}})
	}
	// The portal's notice about a deadline change, then a comment.
	api.set(func() bitrix.Task { x := task(1, 2, me, "a"); x.Deadline = "2026-12-05"; return x }())
	msg("chat10", 0, "Крайний срок изменён", true, false)
	msg("chat10", 20, "посмотри, пожалуйста", false, false)
	msg("chat40", 20, "not my task", false, false)
	msg("20", 20, "private", false, false)
	msg("chat10", me, "my own", false, true)

	deadline := time.Now().Add(2 * time.Second)
	for len(rec.kinds()) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	got := rec.kinds()
	if want := []string{"updated:1", "comment:1"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	c := rec.got[1].Comment
	if c == nil || c.Text != "посмотри, пожалуйста" || c.Author != "Иван" {
		t.Fatalf("comment %+v", c)
	}
}

func TestDeferredTasksAreNotActiveWork(t *testing.T) {
	ctx := context.Background()
	old := task(8, 6, me, "отложена давно")
	api := &fakeAPI{tasks: map[int64]bitrix.Task{1: task(1, 3, me, "a"), 8: old}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	_ = w.Seed(ctx)

	// A comment bumps the deferred task's activity: it is not a new task.
	old.ActivityDate = "2026-11-30T10:00:00+03:00"
	api.set(old)
	_ = w.pollSince(ctx, time.Now())
	if got := rec.kinds(); len(got) != 0 {
		t.Fatalf("deferred task reported: %v", got)
	}

	// An active task deferred leaves the list as "closed" with status deferred.
	api.set(task(1, 6, me, "a"))
	_ = w.pollSince(ctx, time.Now())
	if got := rec.kinds(); !slices.Equal(got, []string{"closed:1"}) || rec.got[0].Task.Status != "deferred" {
		t.Fatalf("got %v %+v", got, rec.got)
	}

	// Taken back into work: an update with the status.
	rec.got = nil
	api.set(task(1, 3, me, "a"))
	_ = w.pollSince(ctx, time.Now())
	if got := rec.kinds(); !slices.Equal(got, []string{"updated:1"}) {
		t.Fatalf("got %v", got)
	}
}

func TestActivityWithoutPushIsReported(t *testing.T) {
	ctx := context.Background()
	a := task(1, 3, me, "a")
	a.ActivityDate = "2026-11-30T10:00:00+03:00"
	api := &fakeAPI{tasks: map[int64]bitrix.Task{1: a}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	_ = w.Seed(ctx)

	a.ActivityDate = "2026-11-30T11:00:00+03:00"
	api.set(a)
	_ = w.pollSince(ctx, time.Now())
	if len(rec.got) != 1 || rec.got[0].Kind != KindUpdated || !slices.Equal(rec.got[0].Fields, []string{"activity"}) {
		t.Fatalf("got %+v", rec.got)
	}
	rec.got = nil
	_ = w.pollSince(ctx, time.Now())
	if len(rec.got) != 0 {
		t.Fatalf("reported twice: %+v", rec.got)
	}
}

func TestPushedCommentsAndOwnMessagesDoNotRepeatAsActivity(t *testing.T) {
	a := task(1, 3, me, "a")
	a.ActivityDate = "t0"
	api := &fakeAPI{tasks: map[int64]bitrix.Task{1: a}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	w.Poll, w.Debounce = time.Hour, 20*time.Millisecond
	_ = w.Seed(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)
	wait := func() {
		time.Sleep(100 * time.Millisecond)
	}
	msg := func(from int64, mine bool) {
		w.Message(bitrix.Event{Event: bitrix.EvMessage, Payload: bitrix.Payload{
			DialogID: "chat10", SenderID: from, Text: "x", IsFromMe: mine, MessageID: 1,
		}})
	}

	// Someone's comment: one "comment", no "activity" update.
	a.ActivityDate = "t1"
	api.set(a)
	msg(20, false)
	wait()
	if got := rec.kinds(); !slices.Equal(got, []string{"comment:1"}) {
		t.Fatalf("got %v", got)
	}

	// My own comment: nothing, and the poll does not report it later.
	rec.got = nil
	a.ActivityDate = "t2"
	api.set(a)
	msg(me, true)
	wait()
	_ = w.pollSince(context.Background(), time.Now())
	if got := rec.kinds(); len(got) != 0 {
		t.Fatalf("own message reported: %v", got)
	}
}

func TestHandedOverTaskIsReportedAndCreatorTasksAreNotNew(t *testing.T) {
	api := &fakeAPI{tasks: map[int64]bitrix.Task{1: task(1, 2, me, "mine")}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	_ = w.Seed(context.Background())

	// Handed over: the user only created it now.
	h := task(1, 2, 99, "mine")
	h.CreatedBy = bitrix.ID(fmt.Sprint(me))
	api.set(h)
	// A task the user created for someone else is not work to report.
	c := task(2, 2, 99, "delegated")
	c.CreatedBy = bitrix.ID(fmt.Sprint(me))
	api.set(c)
	if err := w.pollSince(context.Background(), time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rec.kinds(); !slices.Equal(got, []string{"updated:1"}) || !slices.Equal(rec.got[0].Fields, []string{"responsible"}) {
		t.Fatalf("got %v", got)
	}
}

func TestSnapshotIgnoresFormatNoise(t *testing.T) {
	a, b := task(1, 2, me, "t"), task(1, 2, me, "t")
	a.Deadline, b.Deadline = "2026-12-01T18:00:00+03:00", "2026-12-01T15:00:00+00:00"
	a.ActivityDate, b.ActivityDate = "2026-11-30T10:00:00+07:00", "2026-11-30T03:00:00Z"
	a.Description, b.Description = "one\r\ntwo \n", "one\ntwo"
	if f := diff(snap(a), snap(b)); len(f) != 0 {
		t.Fatalf("fields %v", f)
	}
	b.Deadline = "2026-12-01T16:00:00Z"
	if f := diff(snap(a), snap(b)); !slices.Equal(f, []string{"deadline"}) {
		t.Fatalf("fields %v", f)
	}
}

func TestKnownMapDropsInactiveWhenTooBig(t *testing.T) {
	w := &Watcher{Me: func() int64 { return me }, API: &fakeAPI{tasks: map[int64]bitrix.Task{}}}
	w.init()
	for i := int64(1); i <= maxKnown; i++ {
		w.known[i] = snap(task(i, 5, me, "done"))
	}
	w.known[maxKnown+1] = snap(task(maxKnown+1, 2, me, "active"))
	w.observe(task(maxKnown+2, 2, me, "new"), nil, false)
	if len(w.known) != 2 {
		t.Fatalf("known %d, want the 2 active ones", len(w.known))
	}
}

// A task deleted after the poll listed it is skipped, not an error.
func TestCheckSkipsTaskThatIsGone(t *testing.T) {
	api := &fakeAPI{tasks: map[int64]bitrix.Task{}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	if err := w.check(context.Background(), 404, nil, false); err != nil {
		t.Fatalf("got %v", err)
	}
	if len(rec.got) != 0 {
		t.Fatalf("got %v", rec.kinds())
	}
}

func TestStageChangeIsReported(t *testing.T) {
	ctx := context.Background()
	a := task(1, 3, me, "a")
	a.StageID, a.StageTitle = "310", "ФРОНТ/В РАБОТЕ"
	api := &fakeAPI{tasks: map[int64]bitrix.Task{1: a}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	_ = w.Seed(ctx)
	a.StageID, a.StageTitle = "308", "На доработку"
	api.set(a)
	_ = w.pollSince(ctx, time.Now())
	if len(rec.got) != 1 || !slices.Equal(rec.got[0].Fields, []string{"stage"}) {
		t.Fatalf("got %+v", rec.got)
	}
	// Where it came from tells whom a move back is for.
	if c := rec.got[0]; c.StageFrom != "ФРОНТ/В РАБОТЕ" || c.Task.Stage != "На доработку" {
		t.Fatalf("from %q to %q", c.StageFrom, c.Task.Stage)
	}
	// A renamed stage is not a move.
	a.StageTitle = "НА ДОРАБОТКУ"
	api.set(a)
	_ = w.pollSince(ctx, time.Now())
	if len(rec.got) != 1 {
		t.Fatalf("a rename was reported: %+v", rec.got[1:])
	}
}
