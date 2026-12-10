// A task's deadline computed from an estimate in hours.
package tasks

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"b24bridge/internal/bitrix"
)

// WorkAPI is what setting a deadline needs from the Bitrix24 client.
type WorkAPI interface {
	TaskDetail(ctx context.Context, taskID int64) (bitrix.Task, error)
	SetTaskDeadline(ctx context.Context, taskID int64, deadline string) error
}

// ErrBadRequest marks a refusal caused by what was asked.
var ErrBadRequest = errors.New("bad request")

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
