package mcpserver

import (
	"context"
	"fmt"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"

	"b24bridge/internal/tasks"
)

// maxNote keeps an estimate's breakdown short enough to show in a panel.
const maxNote = 2000

// addWorkTools registers task_estimate. Without approvals no tool writes a
// deadline: an agent proposes, the user sets it in the panel.
func addWorkTools(s *server.MCPServer, h *handlers) {
	estimateDesc := "Propose an estimate in person-hours for a task. Returns the deadline it gives (8 hours a working day, rounded up to days, counted from the next working day) and saves the proposal for the user, who sets the deadline with a button in the Orca panel. Nothing in Bitrix24 changes and you cannot set the deadline yourself."
	if h.d.Approvals {
		estimateDesc = "Propose an estimate in person-hours for a task. Returns the deadline it gives (8 hours a working day, rounded up to days, counted from the next working day) and saves the proposal. Nothing in Bitrix24 changes: ask the owner in this chat, and on their yes call task_deadline_set with that deadline."
	}
	s.AddTool(mcp.NewTool("task_estimate",
		mcp.WithDescription(estimateDesc),
		mcp.WithNumber("task_id", mcp.Required()),
		mcp.WithNumber("hours", mcp.Required(), mcp.Description("estimated person-hours of the work you were asked to do")),
		mcp.WithString("breakdown", mcp.Description("a few short lines: what the hours consist of")),
	), h.taskEstimate)
	addResultTools(s, h)
}

// maxResult bounds what an agent writes.
const maxResult = 6000

// maxBotName bounds the name task_take records.
const maxBotName = 64

// addResultTools registers task_result. There is deliberately no tool that
// writes to a task chat without the user's approval.
func addResultTools(s *server.MCPServer, h *handlers) {
	s.AddTool(mcp.NewTool("task_result",
		mcp.WithDescription("Save a brief result of the task for the frontend developers: which endpoints, fields and parameters changed and how to use them (say so if the frontend needs nothing). It appears in the result block of the task card in Orca, where the user can edit it and, when it is worth it, write it into the task's own \"Результат\" in Bitrix24. Replaces the earlier text; nothing is written to Bitrix24 by this call."),
		mcp.WithNumber("task_id", mcp.Required()),
		mcp.WithString("summary", mcp.Required(), mcp.Description("the brief result for the frontend: endpoints, fields, parameters, examples; no implementation details")),
		mcp.WithString("branch", mcp.Description("the branch with the work")),
	), h.taskResult)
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
		return structured(e, fmt.Sprintf("%g h = %d working day(s). Not saved: %s", e.Hours, e.Days, e.Reason)), nil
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
	next := "the user sets it in the Orca panel"
	if h.d.Approvals {
		next = "ask the owner in this chat; on their yes call task_deadline_set with this deadline"
	}
	return structured(e, fmt.Sprintf("%g h = %d working day(s), deadline %s. Saved: %s.", e.Hours, e.Days, e.Deadline, next)), nil
}

func (h *handlers) taskTake(ctx context.Context, r mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id := int64(r.GetInt("task_id", 0))
	if id <= 0 {
		return errResult(fmt.Errorf("task_id is required"))
	}
	// Several bots share this server: each names itself.
	bot := strings.Join(strings.Fields(r.GetString("bot", "")), " ")
	if bot == "" {
		bot = h.d.BotName
	}
	if len([]rune(bot)) > maxBotName {
		return errResult(fmt.Errorf("bot: a name of at most %d characters", maxBotName))
	}
	if _, err := h.d.B24.TaskDetail(ctx, id); err != nil {
		return errResult(err)
	}
	link, err := h.d.Inbox.Store.SaveBotLink(ctx, id, bot, "bot")
	if err != nil {
		return errResult(err)
	}
	if h.d.OnTake != nil {
		h.d.OnTake(link)
	}
	return mcp.NewToolResultText(fmt.Sprintf("recorded: task %d is with %s", id, bot)), nil
}
