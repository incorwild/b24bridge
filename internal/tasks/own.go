package tasks

import (
	"context"
	"strconv"
	"time"
)

// The bridge's own writes (stage, deadline) come back from the portal like
// anyone's change. The watcher is told about them first, so it does not report
// the user's own action to the user.

const (
	// ownTTL is how long an announced change may take to show up.
	ownTTL = 5 * time.Minute
	// ownQuiet covers the portal's notice in the task chat that follows it,
	// which moves the activity date again.
	ownQuiet = 30 * time.Second
)

type ownChange struct {
	value string
	until time.Time
}

// expect announces that field ("stage", "deadline") of a task is about to get
// value, in the form snapshots hold it.
func (w *Watcher) expect(taskID int64, field, value string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.init()
	now := w.now()
	for id, fields := range w.own {
		for f, c := range fields {
			if !now.Before(c.until) {
				delete(fields, f)
			}
		}
		if len(fields) == 0 && id != taskID {
			delete(w.own, id)
		}
	}
	for id, until := range w.quiet {
		if !now.Before(until) {
			delete(w.quiet, id)
		}
	}
	if w.own[taskID] == nil {
		w.own[taskID] = map[string]ownChange{}
	}
	w.own[taskID][field] = ownChange{value: value, until: now.Add(ownTTL)}
}

func (w *Watcher) forget(taskID int64, field string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.own[taskID], field)
}

// withoutOwnLocked drops the changed fields the bridge made itself. quiet: a
// bare activity change right now is the echo of such a write.
func (w *Watcher) withoutOwnLocked(taskID int64, fields []string, now snapshot) (rest []string, quiet bool) {
	t := w.now()
	for _, f := range fields {
		want, ok := w.own[taskID][f]
		got := map[string]string{"stage": now.stage, "deadline": now.deadline}[f]
		if ok && t.Before(want.until) && want.value == got {
			delete(w.own[taskID], f)
			w.quiet[taskID] = t.Add(ownQuiet)
			continue
		}
		rest = append(rest, f)
	}
	return rest, t.Before(w.quiet[taskID])
}

// Track wraps api so that the watcher stays silent about what is written
// through it.
func (w *Watcher) Track(api WorkAPI) WorkAPI { return tracked{api, w} }

type tracked struct {
	WorkAPI
	w *Watcher
}

func (t tracked) MoveTaskStage(ctx context.Context, taskID, stageID int64) error {
	// Announced before the call: a poll may see the change before it returns.
	t.w.expect(taskID, "stage", strconv.FormatInt(stageID, 10))
	err := t.WorkAPI.MoveTaskStage(ctx, taskID, stageID)
	if err != nil {
		t.w.forget(taskID, "stage")
	}
	return err
}

func (t tracked) SetTaskDeadline(ctx context.Context, taskID int64, deadline string) error {
	t.w.expect(taskID, "deadline", normTime(deadline))
	err := t.WorkAPI.SetTaskDeadline(ctx, taskID, deadline)
	if err != nil {
		t.w.forget(taskID, "deadline")
	}
	return err
}
