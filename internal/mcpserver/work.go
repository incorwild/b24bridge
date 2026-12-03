package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"b24bridge/internal/tasks"
)

// maxNote keeps an estimate's breakdown short enough to show in a panel.
const maxNote = 2000

// addWorkTools registers task_estimate. There is deliberately no tool that
// writes a deadline: an agent proposes, the user sets it.
func addWorkTools(s *server.MCPServer, h *handlers) {
	s.AddTool(mcp.NewTool("task_estimate",
		mcp.WithDescription("Propose an estimate in person-hours for a task. Returns the deadline it gives (8 hours a working day, rounded up to days, counted from the next working day) and saves the proposal for the user, who sets the deadline with a button in the Orca panel. Nothing in Bitrix24 changes and you cannot set the deadline yourself."),
		mcp.WithNumber("task_id", mcp.Required()),
		mcp.WithNumber("hours", mcp.Required(), mcp.Description("estimated person-hours of the work you were asked to do")),
		mcp.WithString("breakdown", mcp.Description("a few short lines: what the hours consist of")),
	), h.taskEstimate)
	addResultTools(s, h)
}

// maxResult and maxChatNote bound what an agent writes.
const (
	maxResult   = 6000
	maxChatNote = 1500
	// noteEvery is the least time between an agent's messages to one task chat.
	noteEvery = 30 * time.Second
)

// addResultTools registers task_result and task_note.
func addResultTools(s *server.MCPServer, h *handlers) {
	s.AddTool(mcp.NewTool("task_result",
		mcp.WithDescription("Save a brief result of the task for the frontend developers: which endpoints, fields and parameters changed and how to use them (say so if the frontend needs nothing). It appears in the result block of the task card in Orca, where the user can edit it and, when it is worth it, write it into the task's own \"Результат\" in Bitrix24. Replaces the earlier text; nothing is written to Bitrix24 by this call."),
		mcp.WithNumber("task_id", mcp.Required()),
		mcp.WithString("summary", mcp.Required(), mcp.Description("the brief result for the frontend: endpoints, fields, parameters, examples; no implementation details")),
		mcp.WithString("branch", mcp.Description("the branch with the work")),
	), h.taskResult)
	s.AddTool(mcp.NewTool("task_note",
		mcp.WithDescription("Write one short message to the task's chat in Bitrix24 on the user's behalf, at once and without approval (it starts with a robot mark). Only for a status such as \"ready in branch X, sent for review\"; questions to people go through propose_reply. At most one message per half minute per task."),
		mcp.WithNumber("task_id", mcp.Required()),
		mcp.WithString("text", mcp.Required(), mcp.Description("the message, up to 1500 characters")),
		mcp.WithDestructiveHintAnnotation(true),
	), h.taskNote)
}

func (h *handlers) taskResult(ctx context.Context, r mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id := int64(r.GetInt("task_id", 0))
	text := strings.TrimSpace(r.GetString("summary", ""))
	if id <= 0 || text == "" {
		return errResult(fmt.Errorf("task_id and summary are required"))
	}
	if h.d.Inbox == nil {
		return errResult(fmt.Errorf("results need the inbox database, which is not available"))
	}
	if rs := []rune(text); len(rs) > maxResult {
		text = string(rs[:maxResult]) + "…"
	}
	branch := strings.TrimSpace(r.GetString("branch", ""))
	if err := h.d.Inbox.Store.SaveResult(ctx, id, text, branch, "agent"); err != nil {
		return errResult(err)
	}
	if h.d.OnResult != nil {
		res, _, _ := h.d.Inbox.Store.Result(ctx, id)
		title := ""
		if t, err := h.d.B24.TaskDetail(ctx, id); err == nil {
			title = t.Title
		}
		h.d.OnResult(res, title)
	}
	return mcp.NewToolResultText("saved: the result shows in the task card in Orca"), nil
}

func (h *handlers) taskNote(ctx context.Context, r mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id := int64(r.GetInt("task_id", 0))
	text := strings.TrimSpace(r.GetString("text", ""))
	if id <= 0 || text == "" {
		return errResult(fmt.Errorf("task_id and text are required"))
	}
	if rs := []rune(text); len(rs) > maxChatNote {
		text = string(rs[:maxChatNote]) + "…"
	}
	t, err := h.d.B24.TaskDetail(ctx, id)
	if err != nil {
		return errResult(err)
	}
	if !t.Active() || t.ChatID.Int() <= 0 {
		return errResult(fmt.Errorf("task %d is closed or has no chat", id))
	}
	h.noteMu.Lock()
	if last, ok := h.noteAt[id]; ok && time.Since(last) < noteEvery {
		h.noteMu.Unlock()
		return errResult(fmt.Errorf("a message to this chat went out a moment ago; write again in %s", (noteEvery - time.Since(last)).Round(time.Second)))
	}
	h.noteAt[id] = time.Now()
	h.noteMu.Unlock()
	msgID, err := h.d.B24.SendMessage(ctx, fmt.Sprintf("chat%d", t.ChatID.Int()), "🤖 "+text)
	if err != nil {
		h.noteMu.Lock()
		delete(h.noteAt, id)
		h.noteMu.Unlock()
		return errResult(err)
	}
	return mcp.NewToolResultText(fmt.Sprintf("sent to the task chat, message_id %d", msgID)), nil
}

func (h *handlers) taskEstimate(ctx context.Context, r mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, hours := int64(r.GetInt("task_id", 0)), r.GetFloat("hours", 0)
	if id <= 0 {
		return errResult(fmt.Errorf("task_id is required"))
	}
	if h.d.Inbox == nil {
		return errResult(fmt.Errorf("estimates need the inbox database, which is not available"))
	}
	e, err := tasks.EstimateDeadline(ctx, h.d.B24, h.d.Calendar, id, hours)
	if err != nil {
		return errResult(err)
	}
	if !e.CanSet {
		return mcp.NewToolResultStructured(e, fmt.Sprintf("%g h = %d working day(s). Not saved: %s", e.Hours, e.Days, e.Reason)), nil
	}
	note := []rune(strings.TrimSpace(r.GetString("breakdown", "")))
	if len(note) > maxNote {
		note = note[:maxNote]
	}
	if err := h.d.Inbox.Store.SaveEstimate(ctx, id, hours, string(note)); err != nil {
		return errResult(err)
	}
	if h.d.OnEstimate != nil {
		h.d.OnEstimate(e)
	}
	return mcp.NewToolResultStructured(e, fmt.Sprintf("%g h = %d working day(s), deadline %s. Saved: the user sets it in the Orca panel.", e.Hours, e.Days, e.Deadline)), nil
}
