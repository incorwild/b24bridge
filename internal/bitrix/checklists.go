package bitrix

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"
)

// ChecklistItem is one row of a task's checklists. The portal returns them
// flat: a row with ParentID 0 is a checklist's heading, the others hang under
// their parent.
type ChecklistItem struct {
	ID          ID     `json:"ID"`
	ParentID    ID     `json:"PARENT_ID"`
	Title       string `json:"TITLE"`
	SortIndex   ID     `json:"SORT_INDEX"`
	IsComplete  string `json:"IS_COMPLETE"`
	IsImportant string `json:"IS_IMPORTANT"`
}

// TaskChecklist reads the rows of all the task's checklists.
func (c *Client) TaskChecklist(ctx context.Context, taskID int64) ([]ChecklistItem, error) {
	var items []ChecklistItem
	var raw json.RawMessage
	// A legacy method: the parameter is TASKID, and an unknown one beside it
	// makes the portal reject the call.
	err := c.Call(ctx, "task.checklistitem.getlist", url.Values{"TASKID": {strconv.FormatInt(taskID, 10)}}, &raw)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}
