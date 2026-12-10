package tasks

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"b24bridge/internal/bitrix"
	"b24bridge/internal/inbox"
)

// MaxResult bounds the text of a task's result.
const MaxResult = 6000

// ResultAPI is what writing into a task's "Результат" block needs.
type ResultAPI interface {
	TaskDetail(ctx context.Context, taskID int64) (bitrix.Task, error)
	PostResultComment(ctx context.Context, taskID int64, text string) (int64, error)
	MarkResultComment(ctx context.Context, commentID int64) error
}

// ErrConflict marks a write refused because of the task's state: it is
// closed, or the text is already there.
var ErrConflict = fmt.Errorf("conflict")

// ResultPoster writes a task's result into Bitrix24's own "Результат" block:
// a task comment marked as the result. The panel and an agent's approved call
// share one poster, so that a double press or a retry never posts twice.
type ResultPoster struct {
	API   ResultAPI
	Store *inbox.Store

	mu sync.Mutex // one write at a time
	// halfDone keeps the comment of a write that was posted but not marked,
	// by task and text, so a retry marks it instead of posting a second one.
	halfDone map[string]int64
}

// Post writes text, or the saved result of the task when text is empty, and
// returns the comment id.
func (p *ResultPoster) Post(ctx context.Context, taskID int64, text string) (int64, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		saved, found, err := p.Store.Result(ctx, taskID)
		if err != nil {
			return 0, err
		}
		if !found {
			return 0, fmt.Errorf("%w: no text: give it, or save the result of the task first", ErrBadRequest)
		}
		text = saved.Text
	}
	if len([]rune(text)) > MaxResult {
		return 0, fmt.Errorf("%w: text is longer than %d characters", ErrBadRequest, MaxResult)
	}
	t, err := p.API.TaskDetail(ctx, taskID)
	if err != nil {
		return 0, err
	}
	if !t.Active() {
		return 0, fmt.Errorf("%w: the task is closed", ErrConflict)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if saved, found, _ := p.Store.Result(ctx, taskID); found && saved.PostedAt != "" && saved.Text == text {
		return 0, fmt.Errorf("%w: this text is already in the task's result block", ErrConflict)
	}
	key := strconv.FormatInt(taskID, 10) + "|" + text
	commentID := p.halfDone[key]
	if commentID == 0 {
		if commentID, err = p.API.PostResultComment(ctx, taskID, text); err != nil {
			return 0, err
		}
	}
	if err := p.API.MarkResultComment(ctx, commentID); err != nil {
		// The comment is there: the next try marks it rather than posting again.
		if p.halfDone == nil {
			p.halfDone = map[string]int64{}
		}
		p.halfDone[key] = commentID
		return 0, err
	}
	delete(p.halfDone, key)
	if err := p.Store.SaveResult(ctx, taskID, text, "", "user"); err == nil {
		_ = p.Store.MarkResultPosted(ctx, taskID)
	}
	return commentID, nil
}
