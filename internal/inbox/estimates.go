package inbox

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Estimate is an agent's proposal for a task, waiting for the user to set the
// deadline. A task has at most one; a new proposal replaces it.
type Estimate struct {
	TaskID    int64   `json:"task_id"`
	Hours     float64 `json:"hours"`
	Note      string  `json:"note,omitempty"`
	CreatedAt string  `json:"created_at"`
}

func (s *Store) SaveEstimate(ctx context.Context, taskID int64, hours float64, note string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO estimates (task_id, hours, note, created_at) VALUES (?,?,?,?)
		 ON CONFLICT(task_id) DO UPDATE SET hours=excluded.hours, note=excluded.note, created_at=excluded.created_at`,
		taskID, hours, note, time.Now().UTC().Format(time.RFC3339))
	return err
}

// Estimate returns the proposal for a task; ok is false when there is none.
func (s *Store) Estimate(ctx context.Context, taskID int64) (e Estimate, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT task_id, hours, note, created_at FROM estimates WHERE task_id=?`, taskID).
		Scan(&e.TaskID, &e.Hours, &e.Note, &e.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Estimate{}, false, nil
	}
	return e, err == nil, err
}

func (s *Store) DeleteEstimate(ctx context.Context, taskID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM estimates WHERE task_id=?`, taskID)
	return err
}
