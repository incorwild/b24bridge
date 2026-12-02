// What happens when the user takes a task into work: the kanban stage, and a
// deadline computed from an estimate in hours.
package tasks

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"b24bridge/internal/bitrix"
)

// DefaultWorkStages are tried in order against a group's stage titles.
//
// The portal's projects name the backend column "БЭКЭНД/В РАБОТЕ" or
// "БЭК/В РАБОТЕ", and some have only "В РАБОТЕ".
var DefaultWorkStages = []string{"бэкенд/в работе", "бэк/в работе", "в работе"}

// WorkAPI is what taking a task into work needs from the Bitrix24 client.
type WorkAPI interface {
	TaskDetail(ctx context.Context, taskID int64) (bitrix.Task, error)
	TaskStages(ctx context.Context, groupID int64) ([]bitrix.Stage, error)
	MoveTaskStage(ctx context.Context, taskID, stageID int64) error
	SetTaskDeadline(ctx context.Context, taskID int64, deadline string) error
}

// ErrBadRequest marks a refusal caused by what was asked.
var ErrBadRequest = errors.New("bad request")

// stageKey compares titles the way people write them: "БЭКЭНД/В РАБОТЕ" and
// "бекенд / в работе" are the same stage.
func stageKey(s string) string {
	s = strings.NewReplacer("ё", "е", "э", "е").Replace(strings.ToLower(s))
	return strings.Join(strings.Fields(s), "")
}

// PickStage returns the first of names that a stage is titled, in the order of
// names. Only whole titles match: "в работе" never picks "фронт/в работе".
func PickStage(stages []bitrix.Stage, names []string) (bitrix.Stage, bool) {
	for _, n := range names {
		for _, s := range stages {
			if stageKey(n) != "" && stageKey(s.Title) == stageKey(n) {
				return s, true
			}
		}
	}
	return bitrix.Stage{}, false
}

type StageResult struct {
	Moved bool `json:"moved"`
	// Stage the task is in afterwards; empty when unknown.
	Stage    string `json:"stage,omitempty"`
	Previous string `json:"previous,omitempty"`
	// Reason says why nothing was moved.
	Reason string `json:"reason,omitempty"`
}

// StartStage moves the task to the work stage of its group.
func StartStage(ctx context.Context, api WorkAPI, taskID int64, names []string) (StageResult, error) {
	if len(names) == 0 {
		names = DefaultWorkStages
	}
	t, err := api.TaskDetail(ctx, taskID)
	if err != nil {
		return StageResult{}, err
	}
	if !t.Active() {
		return StageResult{Reason: "задача не активна"}, nil
	}
	if t.GroupID.Int() <= 0 {
		return StageResult{Reason: "у задачи нет проекта, а значит и стадий"}, nil
	}
	stages, err := api.TaskStages(ctx, t.GroupID.Int())
	if err != nil {
		return StageResult{}, err
	}
	var current string
	var titles []string
	for _, s := range stages {
		titles = append(titles, s.Title)
		if s.ID.Int() == t.StageID.Int() {
			current = s.Title
		}
	}
	want, ok := PickStage(stages, names)
	if !ok {
		return StageResult{Stage: current, Reason: fmt.Sprintf("в проекте нет стадии «%s»; есть: %s",
			strings.Join(names, "» или «"), strings.Join(titles, ", "))}, nil
	}
	if want.ID.Int() == t.StageID.Int() {
		return StageResult{Stage: want.Title, Reason: "уже на этой стадии"}, nil
	}
	if err := api.MoveTaskStage(ctx, taskID, want.ID.Int()); err != nil {
		return StageResult{}, err
	}
	return StageResult{Moved: true, Stage: want.Title, Previous: current}, nil
}

// HoursPerDay turns an estimate into working days.
const HoursPerDay = 8

// maxHours guards against a mistaken estimate (about half a year of work).
const maxHours = 1000

// Calendar computes deadlines. The zero value is Moscow time, 19:00.
type Calendar struct {
	Location     *time.Location
	Hour, Minute int
	Now          func() time.Time
}

// ParseCalendar reads a zone name and "HH:MM"; empty values take the defaults.
func ParseCalendar(zone, clock string) (Calendar, error) {
	var c Calendar
	if zone != "" {
		l, err := time.LoadLocation(zone)
		if err != nil {
			return c, fmt.Errorf("time zone %q: %w", zone, err)
		}
		c.Location = l
	}
	if clock != "" {
		t, err := time.Parse("15:04", clock)
		if err != nil || t.Hour() == 0 && t.Minute() == 0 {
			return c, fmt.Errorf("deadline time %q: want HH:MM after midnight", clock)
		}
		c.Hour, c.Minute = t.Hour(), t.Minute()
	}
	return c, nil
}

// Days is the working days an estimate needs, rounded up: 12 hours are 2.
func Days(hours float64) int { return int(math.Ceil(hours / HoursPerDay)) }

// Deadline is the end of the days-th working day after today (Saturdays and
// Sundays are skipped; public holidays are not known).
func (c Calendar) Deadline(days int) time.Time {
	loc := c.Location
	if loc == nil {
		var err error
		if loc, err = time.LoadLocation("Europe/Moscow"); err != nil {
			loc = time.FixedZone("MSK", 3*60*60)
		}
	}
	hour, minute := c.Hour, c.Minute
	if hour == 0 && minute == 0 {
		hour = 19
	}
	now := time.Now
	if c.Now != nil {
		now = c.Now
	}
	y, m, d := now().In(loc).Date()
	day := time.Date(y, m, d, hour, minute, 0, 0, loc)
	for left := days; left > 0; {
		day = day.AddDate(0, 0, 1)
		if wd := day.Weekday(); wd != time.Saturday && wd != time.Sunday {
			left--
		}
	}
	return day
}

type Estimate struct {
	TaskID int64   `json:"task_id"`
	Title  string  `json:"title,omitempty"`
	Hours  float64 `json:"hours"`
	Days   int     `json:"days"`
	// Deadline that the estimate gives.
	Deadline        string `json:"deadline"`
	CurrentDeadline string `json:"current_deadline,omitempty"`
	// CanSet: the task is active and has no deadline yet.
	CanSet bool   `json:"can_set"`
	Set    bool   `json:"set"`
	Reason string `json:"reason,omitempty"`
}

// EstimateDeadline computes the deadline for hours of work without changing
// anything.
func EstimateDeadline(ctx context.Context, api WorkAPI, cal Calendar, taskID int64, hours float64) (Estimate, error) {
	if !(hours > 0 && hours <= maxHours) {
		return Estimate{}, fmt.Errorf("%w: hours must be more than 0 and at most %d", ErrBadRequest, maxHours)
	}
	t, err := api.TaskDetail(ctx, taskID)
	if err != nil {
		return Estimate{}, err
	}
	days := Days(hours)
	e := Estimate{TaskID: taskID, Title: t.Title, Hours: hours, Days: days,
		Deadline: cal.Deadline(days).Format(time.RFC3339), CurrentDeadline: t.Deadline, CanSet: true}
	switch {
	case !t.Active():
		e.CanSet, e.Reason = false, "задача не активна"
	case t.Deadline != "":
		e.CanSet, e.Reason = false, "крайний срок уже стоит, он не меняется"
	}
	return e, nil
}

// SetDeadline writes the estimated deadline to a task that has none. A
// deadline someone already set is never replaced. shown, when given, is the
// date the user agreed to: if the estimate now gives another one (the day has
// changed), nothing is written.
func SetDeadline(ctx context.Context, api WorkAPI, cal Calendar, taskID int64, hours float64, shown string) (Estimate, error) {
	e, err := EstimateDeadline(ctx, api, cal, taskID, hours)
	if err != nil || !e.CanSet {
		return e, err
	}
	if shown != "" && shown != e.Deadline {
		e.Reason = "расчётная дата изменилась, проверьте её и нажмите ещё раз"
		return e, nil
	}
	if err := api.SetTaskDeadline(ctx, taskID, e.Deadline); err != nil {
		return e, err
	}
	e.Set = true
	return e, nil
}
