package tasks

import (
	"context"
	"errors"
	"testing"
	"time"

	"b24bridge/internal/bitrix"
)

type fakeWork struct {
	task     bitrix.Task
	deadline []string
}

func (f *fakeWork) TaskDetail(context.Context, int64) (bitrix.Task, error) { return f.task, nil }
func (f *fakeWork) SetTaskDeadline(_ context.Context, _ int64, d string) error {
	f.deadline = append(f.deadline, d)
	return nil
}

func TestDeadlineCalendar(t *testing.T) {
	cal, err := ParseCalendar("", "")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) {
		now, _ := time.Parse(time.RFC3339, s)
		cal.Now = func() time.Time { return now }
	}
	for _, c := range []struct {
		now   string
		hours float64
		want  string
	}{
		{"2026-12-01T12:00:00+03:00", 12, "2026-12-03T19:00:00+03:00"}, // Tue + 2 days = Thu
		{"2026-12-01T12:00:00+03:00", 8, "2026-12-02T19:00:00+03:00"},
		{"2026-12-01T12:00:00+03:00", 0.5, "2026-12-02T19:00:00+03:00"},
		{"2026-12-04T12:00:00+03:00", 12, "2026-12-08T19:00:00+03:00"}, // Fri skips the weekend
		{"2026-12-05T12:00:00+03:00", 8, "2026-12-07T19:00:00+03:00"},
		// 01:00 Wednesday in Vietnam is still Tuesday in Moscow.
		{"2026-12-02T01:00:00+07:00", 8, "2026-12-02T19:00:00+03:00"},
	} {
		at(c.now)
		if got := cal.Deadline(Days(c.hours)).Format(time.RFC3339); got != c.want {
			t.Errorf("%s +%gh: %s, want %s", c.now, c.hours, got, c.want)
		}
	}
	if _, err := ParseCalendar("Mars/Base", ""); err == nil {
		t.Error("bad zone accepted")
	}
	if _, err := ParseCalendar("", "25:00"); err == nil {
		t.Error("bad time accepted")
	}
	c2, err := ParseCalendar("Asia/Ho_Chi_Minh", "18:30")
	c2.Now = cal.Now
	if err != nil || c2.Deadline(1).Format(time.RFC3339) != "2026-12-03T18:30:00+07:00" {
		t.Errorf("configured: %v %s", err, c2.Deadline(1).Format(time.RFC3339))
	}
}

func TestSetDeadlineNeverReplaces(t *testing.T) {
	ctx := context.Background()
	f := &fakeWork{task: bitrix.Task{Status: "3", Deadline: "2026-12-03T17:00:00+07:00"}}
	e, err := SetDeadline(ctx, f, Calendar{}, 1, 12, "")
	if err != nil || e.Set || e.CanSet || e.Days != 2 || len(f.deadline) != 0 {
		t.Fatalf("existing deadline: %+v %v %v", e, err, f.deadline)
	}
	f.task.Deadline = ""
	if e, _ = EstimateDeadline(ctx, f, Calendar{}, 1, 12); !e.CanSet || e.Set || len(f.deadline) != 0 {
		t.Fatalf("estimate wrote: %+v %v", e, f.deadline)
	}
	if e, _ = SetDeadline(ctx, f, Calendar{}, 1, 12, "2020-01-01T19:00:00+03:00"); e.Set || e.Reason == "" || len(f.deadline) != 0 {
		t.Fatalf("stale date written: %+v", e)
	}
	e, err = SetDeadline(ctx, f, Calendar{}, 1, 12, e.Deadline)
	if err != nil || !e.Set || len(f.deadline) != 1 || f.deadline[0] != e.Deadline {
		t.Fatalf("set: %+v %v %v", e, err, f.deadline)
	}
	for _, h := range []float64{0, -1, 5000} {
		if _, err := SetDeadline(ctx, f, Calendar{}, 1, h, ""); !errors.Is(err, ErrBadRequest) {
			t.Errorf("hours %g: %v", h, err)
		}
	}
	f.task.Status = "5"
	if e, _ = SetDeadline(ctx, f, Calendar{}, 1, 8, ""); e.Set {
		t.Error("closed task changed")
	}
}
