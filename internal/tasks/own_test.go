package tasks

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"b24bridge/internal/bitrix"
)

type writer struct {
	*fakeAPI
	fail error
}

func (w writer) TaskStages(context.Context, int64) ([]bitrix.Stage, error) { return nil, nil }
func (w writer) MoveTaskStage(context.Context, int64, int64) error         { return w.fail }
func (w writer) SetTaskDeadline(context.Context, int64, string) error      { return w.fail }

func TestOwnWritesAreNotReported(t *testing.T) {
	ctx := context.Background()
	a := task(1, 3, me, "a")
	a.StageID, a.ActivityDate = "310", "2026-12-01T10:00:00+03:00"
	api := &fakeAPI{tasks: map[int64]bitrix.Task{1: a}}
	rec := &recorder{}
	w := newWatcher(api, rec)
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return clock }
	_ = w.Seed(ctx)
	poll := func() {
		api.set(a)
		_ = w.pollSince(ctx, clock)
	}

	// My stage move and deadline, then the portal's notice bumping activity.
	work := w.Track(writer{fakeAPI: api})
	_ = work.MoveTaskStage(ctx, 1, 312)
	_ = work.SetTaskDeadline(ctx, 1, "2026-12-03T19:00:00+03:00")
	a.StageID, a.Deadline, a.ActivityDate = "312", "2026-12-03T23:00:00+07:00", "2026-12-01T10:01:00+03:00"
	poll()
	a.ActivityDate = "2026-12-01T10:01:05+03:00"
	clock = clock.Add(5 * time.Second)
	poll()
	if got := rec.kinds(); len(got) != 0 {
		t.Fatalf("own change reported: %v", rec.got)
	}

	// Someone else moves it afterwards, to the same column or another: reported.
	a.StageID = "320"
	poll()
	a.StageID = "312"
	poll()
	if len(rec.got) != 2 || !slices.Equal(rec.got[1].Fields, []string{"stage"}) {
		t.Fatalf("others: %+v", rec.got)
	}

	// Another field changed together with mine: only that one is reported.
	rec.got = nil
	_ = work.MoveTaskStage(ctx, 1, 400)
	a.StageID, a.Title = "400", "new title"
	poll()
	if len(rec.got) != 1 || !slices.Equal(rec.got[0].Fields, []string{"title"}) {
		t.Fatalf("mixed: %+v", rec.got)
	}

	// A refused write announces nothing; later activity is reported again.
	rec.got = nil
	clock = clock.Add(time.Hour)
	_ = w.Track(writer{fakeAPI: api, fail: errors.New("denied")}).MoveTaskStage(ctx, 1, 500)
	a.StageID = "500"
	poll()
	a.ActivityDate = "2026-12-01T12:00:00+03:00"
	poll()
	if len(rec.got) != 2 || !slices.Equal(rec.got[1].Fields, []string{"activity"}) {
		t.Fatalf("after failure: %+v", rec.got)
	}
}

func TestAnnouncementsExpireAndAreCleanedUp(t *testing.T) {
	w := newWatcher(&fakeAPI{tasks: map[int64]bitrix.Task{}}, &recorder{})
	clock := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	w.now = func() time.Time { return clock }
	w.expect(1, "stage", "10")
	w.expect(2, "stage", "20")
	clock = clock.Add(ownTTL + time.Second)
	w.expect(3, "stage", "30")
	if len(w.own) != 1 || w.own[3]["stage"].value != "30" {
		t.Fatalf("stale announcements kept: %+v", w.own)
	}
}
