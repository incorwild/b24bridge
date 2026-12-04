package bitrix

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// TaskResultItem is one entry of a task's own "Результат" block in Bitrix24.
type TaskResultItem struct {
	ID        ID     `json:"id"`
	CommentID ID     `json:"commentId"`
	CreatedBy ID     `json:"createdBy"`
	CreatedAt string `json:"createdAt"`
	Text      string `json:"text"`
}

// TaskResults lists what is in the task's "Результат" block, oldest first.
func (c *Client) TaskResults(ctx context.Context, taskID int64) ([]TaskResultItem, error) {
	var raw json.RawMessage
	if err := c.Call(ctx, "tasks.task.result.list", url.Values{"taskId": {strconv.FormatInt(taskID, 10)}}, &raw); err != nil {
		return nil, err
	}
	// An empty PHP array for no results, a list otherwise.
	var items []TaskResultItem
	if len(raw) > 0 && raw[0] == '[' {
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
	}
	return items, nil
}

// PlainBB strips the BB markup of a result to readable lines.
func PlainBB(s string) string {
	for _, tag := range []string{"[p]", "[/p]", "[b]", "[/b]", "[i]", "[/i]", "[u]", "[/u]", "[url]", "[/url]"} {
		s = strings.ReplaceAll(s, tag, "")
		s = strings.ReplaceAll(s, strings.ToUpper(tag), "")
	}
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// paragraphs turns plain text into the [p]…[/p] paragraphs Bitrix24 writes.
func paragraphs(text string) string {
	var b strings.Builder
	for _, para := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		if para = strings.TrimSpace(para); para != "" {
			fmt.Fprintf(&b, "[p]\n%s\n[/p]\n", para)
		}
	}
	return strings.TrimSpace(b.String())
}

// PostResultComment posts text as a comment of the task, the form Bitrix24
// makes results from, and returns the comment's id.
func (c *Client) PostResultComment(ctx context.Context, taskID int64, text string) (int64, error) {
	body := paragraphs(text)
	if body == "" {
		return 0, fmt.Errorf("the result text is empty")
	}
	var raw json.RawMessage
	err := c.Call(ctx, "task.commentitem.add", url.Values{
		"TASKID":                 {strconv.FormatInt(taskID, 10)},
		"arFields[POST_MESSAGE]": {body},
	}, &raw)
	if err != nil {
		return 0, fmt.Errorf("comment: %w", err)
	}
	id := commentIDOf(raw)
	if id <= 0 {
		return 0, fmt.Errorf("the portal did not return the comment id (got %.100s)", raw)
	}
	return id, nil
}

// MarkResultComment makes the comment the task's result.
func (c *Client) MarkResultComment(ctx context.Context, commentID int64) error {
	err := c.Call(ctx, "tasks.task.result.addFromComment", url.Values{"commentId": {strconv.FormatInt(commentID, 10)}}, nil)
	if err != nil {
		return fmt.Errorf("the comment %d was posted but not marked as the result: %w", commentID, err)
	}
	return nil
}

// commentIDOf reads the id out of a number, a numeric string or an object.
func commentIDOf(raw json.RawMessage) int64 {
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		v, _ := n.Int64()
		return v
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		v, _ := strconv.ParseInt(s, 10, 64)
		return v
	}
	var o struct {
		ID        ID `json:"id"`
		CommentID ID `json:"commentId"`
	}
	if json.Unmarshal(raw, &o) == nil {
		if o.CommentID.Int() > 0 {
			return o.CommentID.Int()
		}
		return o.ID.Int()
	}
	return 0
}
