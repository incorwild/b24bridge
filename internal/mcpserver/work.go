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

// addWorkTools registers task_estimate. There is deliberately no tool that
// writes a deadline: an agent proposes, the user sets it.
func addWorkTools(s *server.MCPServer, h *handlers) {
	s.AddTool(mcp.NewTool("task_estimate",
		mcp.WithDescription("Propose an estimate in person-hours for a task. Returns the deadline it gives (8 hours a working day, rounded up to days, counted from the next working day) and saves the proposal for the user, who sets the deadline with a button in the Orca panel. Nothing in Bitrix24 changes and you cannot set the deadline yourself."),
		mcp.WithNumber("task_id", mcp.Required()),
		mcp.WithNumber("hours", mcp.Required(), mcp.Description("estimated person-hours of the work you were asked to do")),
		mcp.WithString("breakdown", mcp.Description("a few short lines: what the hours consist of")),
	), h.taskEstimate)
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
