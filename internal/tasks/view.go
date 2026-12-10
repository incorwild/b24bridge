package tasks

import (
	"b24bridge/internal/bitrix"
	"b24bridge/internal/inbox"
)

// View is a task as the API, the MCP tools and the events show it: one
// naming style (snake_case), people with their names, the description as
// plain text and the account's role in the task.
type View struct {
	ID            int64   `json:"id"`
	Title         string  `json:"title"`
	Status        string  `json:"status"`
	Description   string  `json:"description,omitempty"`
	Priority      int64   `json:"priority,omitempty"`
	Deadline      string  `json:"deadline,omitempty"`
	ResponsibleID int64   `json:"responsible_id"`
	Responsible   string  `json:"responsible,omitempty"`
	Accomplices   []int64 `json:"accomplices,omitempty"`
	Auditors      []int64 `json:"auditors,omitempty"`
	CreatorID     int64   `json:"creator_id,omitempty"`
	Creator       string  `json:"creator,omitempty"`
	ChatID        int64   `json:"chat_id"`
	GroupID       int64   `json:"group_id,omitempty"`
	Group         string  `json:"group,omitempty"`
	StageID       int64   `json:"stage_id,omitempty"`
	Stage         string  `json:"stage,omitempty"`
	CreatedDate   string  `json:"created_date,omitempty"`
	ChangedDate   string  `json:"changed_date,omitempty"`
	ClosedDate    string  `json:"closed_date,omitempty"`
	ActivityDate  string  `json:"activity_date,omitempty"`
	MyRole        string  `json:"my_role,omitempty"`
	URL           string  `json:"url"`
	// Filled for a single task only. ChecklistError says they could not be
	// read, so that their absence is not taken for "no checklists".
	Checklists     []CheckItem `json:"checklists,omitempty"`
	ChecklistError string      `json:"checklist_error,omitempty"`
	// Files of the task and its chat (single task only); FilesError says
	// which could not be read.
	Files      []FileRef `json:"files,omitempty"`
	FilesError string    `json:"files_error,omitempty"`
}

// ViewOf builds the View of t for the account me; url is the task page.
func ViewOf(t bitrix.Task, me int64, url string) View {
	v := View{
		ID:            t.ID.Int(),
		Title:         t.Title,
		Status:        bitrix.StatusName(t.Status.Int()),
		Description:   inbox.PlainText(t.Description),
		Priority:      t.Priority.Int(),
		Deadline:      t.Deadline,
		ResponsibleID: t.ResponsibleID.Int(),
		Accomplices:   ids(t.Accomplices),
		Auditors:      ids(t.Auditors),
		CreatorID:     t.CreatedBy.Int(),
		ChatID:        t.ChatID.Int(),
		GroupID:       t.GroupID.Int(),
		StageID:       t.StageID.Int(),
		Stage:         t.StageTitle,
		CreatedDate:   t.CreatedDate,
		ChangedDate:   t.ChangedDate,
		ClosedDate:    t.ClosedDate,
		ActivityDate:  t.ActivityDate,
		MyRole:        t.MyRole(me),
		URL:           url,
	}
	if t.Responsible != nil {
		v.Responsible = t.Responsible.Name
	}
	if t.Creator != nil {
		v.Creator = t.Creator.Name
		if v.CreatorID == 0 {
			v.CreatorID = t.Creator.ID.Int()
		}
	}
	if t.Group != nil {
		v.Group = t.Group.Name
	}
	return v
}

func ids(xs []bitrix.ID) []int64 {
	if len(xs) == 0 {
		return nil
	}
	out := make([]int64, 0, len(xs))
	for _, x := range xs {
		out = append(out, x.Int())
	}
	return out
}
