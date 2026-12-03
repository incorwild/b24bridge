package inbox

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Result is what was done for a task: written by the agent when it finishes
// (and again after a review), editable by the user.
type Result struct {
	TaskID    int64  `json:"task_id"`
	Text      string `json:"text"`
	Branch    string `json:"branch,omitempty"`
	By        string `json:"by"` // "agent" or "user"
	UpdatedAt string `json:"updated_at"`
}

// SaveResult stores the result of a task, replacing the earlier one. An empty
// branch keeps the one already saved.
func (s *Store) SaveResult(ctx context.Context, taskID int64, text, branch, by string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO results (task_id, text, branch, by, updated_at) VALUES (?,?,?,?,?)
		 ON CONFLICT(task_id) DO UPDATE SET text=excluded.text, by=excluded.by, updated_at=excluded.updated_at,
		   branch=CASE WHEN excluded.branch = '' THEN results.branch ELSE excluded.branch END`,
		taskID, text, branch, by, time.Now().UTC().Format(time.RFC3339))
	return err
}

// Result returns the saved result of a task; ok is false when there is none.
func (s *Store) Result(ctx context.Context, taskID int64) (r Result, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT task_id, text, branch, by, updated_at FROM results WHERE task_id=?`, taskID).
		Scan(&r.TaskID, &r.Text, &r.Branch, &r.By, &r.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, false, nil
	}
	return r, err == nil, err
}
