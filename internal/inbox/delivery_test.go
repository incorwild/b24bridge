package inbox

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"b24bridge/internal/bitrix"
)

func noBatch(t *testing.T, got chan Batch, why string) {
	t.Helper()
	select {
	case b := <-got:
		t.Fatalf("%s: unexpected batch %q", why, b.Text)
	case <-time.After(200 * time.Millisecond):
	}
}

// restart returns a second inbox over the same database.
func restart(ctx context.Context, in *Inbox, fp *fakePortal) (*Inbox, chan Batch) {
	next := New(in.Store, fp, in.Me)
	next.Filter = in.Filter
	got := make(chan Batch, 4)
	next.EnableBatching(ctx, 40*time.Millisecond, time.Second, func(b Batch) error { got <- b; return nil })
	return next, got
}

func TestRestartDeliversPendingBatch(t *testing.T) {
	in, fp := newTest(t)
	in.Filter.DirectOnly = true
	c1, stop := context.WithCancel(context.Background())
	in.EnableBatching(c1, time.Hour, 0, func(Batch) error { t.Error("flushed too early"); return nil })
	for _, m := range []bitrix.Event{msg(1, "88", 88, "вопрос"), msg(5, "89", 89, "уже отвечено с телефона")} {
		if err := in.Handle(c1, m); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	fp.hist["89"] = bitrix.History{Messages: []bitrix.HistoryMessage{{ID: 6, AuthorID: me, Text: "ответ"}, {ID: 5, AuthorID: 89}}}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	next, got := restart(ctx, in, fp)
	if err := next.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if b := nextBatch(t, got); b.DialogID != "88" || b.Text != "User88: вопрос" {
		t.Fatalf("batch %+v", b)
	}
	noBatch(t, got, "answered elsewhere")

	// Delivered: a further restart sends nothing.
	again, got := restart(ctx, in, fp)
	if err := again.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	noBatch(t, got, "second restart")
}

func TestFailedBatchIsOfferedAgain(t *testing.T) {
	in, _ := newTest(t)
	in.batchRetry = 150 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	got := make(chan Batch, 4)
	in.EnableBatching(ctx, 20*time.Millisecond, time.Second, func(b Batch) error {
		if calls.Add(1) == 1 {
			return errors.New("down")
		}
		got <- b
		return nil
	})
	_ = in.Handle(ctx, msg(1, "88", 88, "вопрос"))
	time.Sleep(90 * time.Millisecond) // failed once, waiting for the retry
	if items, _ := in.List(ctx, "new", 10, false); len(items) != 1 {
		t.Fatal("an undelivered dialog must stay visible to a polling agent")
	}
	if b := nextBatch(t, got); len(b.Items) != 1 || b.Items[0].MessageID != 1 {
		t.Fatalf("batch %+v", b)
	}
	noBatch(t, got, "after success")
	if n := calls.Load(); n != 2 {
		t.Fatalf("%d calls", n)
	}
}

func TestAnswerStopsRetries(t *testing.T) {
	in, _ := newTest(t)
	in.batchRetry = 80 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	in.EnableBatching(ctx, 20*time.Millisecond, time.Second, func(Batch) error { calls.Add(1); return errors.New("down") })
	_ = in.Handle(ctx, msg(1, "88", 88, "вопрос"))
	time.Sleep(60 * time.Millisecond)
	_ = in.Handle(ctx, msg(2, "88", me, "отвечаю сам"))
	time.Sleep(200 * time.Millisecond)
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d calls", n)
	}
}

// An edit that arrives while the batch is being delivered goes out as well.
func TestEditDuringDelivery(t *testing.T) {
	in, _ := newTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan Batch, 4)
	started, release := make(chan struct{}, 4), make(chan struct{})
	in.EnableBatching(ctx, 20*time.Millisecond, time.Second, func(b Batch) error {
		started <- struct{}{}
		<-release
		got <- b
		return nil
	})
	_ = in.Handle(ctx, msg(1, "88", 88, "в 15"))
	<-started
	ev := msg(1, "88", 88, "в 16")
	ev.Event = bitrix.EvMessageEdited
	if err := in.Handle(ctx, ev); err != nil {
		t.Fatal(err)
	}
	close(release)
	if b := nextBatch(t, got); b.Items[0].Text != "в 15" {
		t.Fatalf("first %+v", b)
	}
	if b := nextBatch(t, got); b.Items[0].Text != "в 16" {
		t.Fatalf("second %+v", b)
	}
	noBatch(t, got, "after the edit")
}

// Private messages read on the phone during a gap are reported, older read
// ones are not, and the default mode leaves read dialogs alone.
func TestBackfillReadDuringGap(t *testing.T) {
	now := time.Now()
	at := func(ago time.Duration) string { return now.Add(-ago).Format(time.RFC3339) }
	for _, c := range []struct {
		direct bool
		gap    time.Time
		want   string
	}{
		{true, now.Add(-10 * time.Minute), "map[12:direct]"},
		{true, time.Time{}, "map[]"},
		{false, now.Add(-10 * time.Minute), "map[]"},
	} {
		in, fp := newTest(t)
		in.Filter.DirectOnly = c.direct
		r := bitrix.RecentItem{ID: "88"}
		r.Message.Date = at(time.Minute)
		fp.unread = []bitrix.RecentItem{r}
		fp.hist["88"] = bitrix.History{Messages: []bitrix.HistoryMessage{
			{ID: 12, AuthorID: 88, Date: at(time.Minute), Text: "в обрыве"},
			{ID: 11, AuthorID: 88, Date: at(time.Hour), Text: "прочитано давно"},
		}}
		if err := in.BackfillGap(context.Background(), now.Add(-24*time.Hour), c.gap); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(labelsOf(t, in)); got != c.want {
			t.Errorf("direct=%v gap=%v: %s, want %s", c.direct, !c.gap.IsZero(), got, c.want)
		}
	}
}

func TestListeningTime(t *testing.T) {
	in, _ := newTest(t)
	ctx := context.Background()
	if v, err := in.Store.Listening(ctx); err != nil || !v.IsZero() {
		t.Fatalf("empty: %v %v", v, err)
	}
	want := time.Now().Truncate(time.Second)
	for _, v := range []time.Time{want.Add(-time.Hour), want} {
		if err := in.Store.SetListening(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	if v, err := in.Store.Listening(ctx); err != nil || !v.Equal(want) {
		t.Fatalf("%v %v", v, err)
	}
}
