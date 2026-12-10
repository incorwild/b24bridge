package bitrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"time"
)

// Task is the subset of tasks.task.get/list the bridge needs. Shapes were
// checked on a cloud portal (2026-11-19): ids come as strings, chatId as a
// number in get and a string in list.
type Task struct {
	ID            ID     `json:"id"`
	Title         string `json:"title"`
	ResponsibleID ID     `json:"responsibleId"`
	Accomplices   []ID   `json:"accomplices"`
	ChatID        ID     `json:"chatId"`
	Status        ID     `json:"status"`
	ActivityDate  string `json:"activityDate"`

	// Filled only by the detailed calls (TaskDetail, ListTasks).
	Description string `json:"description,omitempty"`
	Priority    ID     `json:"priority,omitempty"`
	Deadline    string `json:"deadline,omitempty"`
	CreatedBy   ID     `json:"createdBy,omitempty"`
	CreatedDate string `json:"createdDate,omitempty"`
	ChangedDate string `json:"changedDate,omitempty"`
	ClosedDate  string `json:"closedDate,omitempty"`
	GroupID     ID     `json:"groupId,omitempty"`
	StageID     ID     `json:"stageId,omitempty"` // kanban column in the group
	// StageTitle is the column's name, added by the detailed calls.
	StageTitle  string     `json:"stageTitle,omitempty"`
	Auditors    []ID       `json:"auditors,omitempty"`
	Creator     *TaskUser  `json:"creator,omitempty"`
	Responsible *TaskUser  `json:"responsible,omitempty"`
	Group       *TaskGroup `json:"group,omitempty"`
	// Files are UF_TASK_WEBDAV_FILES, read by TaskDetail only; see
	// TaskAttachments.
	Files AttachIDs `json:"ufTaskWebdavFiles,omitempty"`
}

type TaskUser struct {
	ID   ID     `json:"id"`
	Name string `json:"name"`
}

type TaskGroup struct {
	ID   ID     `json:"id"`
	Name string `json:"name"`
}

// The portal sends an empty PHP array ([]) instead of an object when a task
// has no group (seen on a cloud portal 2026-11-30), and may do the same for
// people; anything but an object reads as empty.
func (g *TaskGroup) UnmarshalJSON(b []byte) error {
	type plain TaskGroup
	*g = TaskGroup{}
	if !isObject(b) {
		return nil
	}
	return json.Unmarshal(b, (*plain)(g))
}

func (u *TaskUser) UnmarshalJSON(b []byte) error {
	type plain TaskUser
	*u = TaskUser{}
	if !isObject(b) {
		return nil
	}
	return json.Unmarshal(b, (*plain)(u))
}

func isObject(b []byte) bool {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\n', '\r':
			continue
		case '{':
			return true
		}
		return false
	}
	return false
}

// Task statuses (tasks.task.* STATUS / REAL_STATUS).
const (
	TaskNew        = 1
	TaskPending    = 2
	TaskInProgress = 3
	TaskReview     = 4 // waiting for the creator's control
	TaskCompleted  = 5
	TaskDeferred   = 6
	TaskDeclined   = 7
)

// StatusName is a stable English name for a status code.
func StatusName(s int64) string {
	switch s {
	case TaskNew:
		return "new"
	case TaskPending:
		return "pending"
	case TaskInProgress:
		return "in_progress"
	case TaskReview:
		return "review"
	case TaskCompleted:
		return "completed"
	case TaskDeferred:
		return "deferred"
	case TaskDeclined:
		return "declined"
	}
	return "unknown"
}

// Closed reports whether the task was completed or declined.
func (t Task) Closed() bool {
	s := t.Status.Int()
	return s == TaskCompleted || s == TaskDeclined
}

// ActiveStatus reports whether a status is on the work list: new, pending,
// in progress or waiting for control. Completed, declined and deferred
// tasks are not (the same split as ListTasks' ActiveOnly).
func ActiveStatus(s int64) bool { return s >= TaskNew && s <= TaskReview }

// Active is ActiveStatus of the task.
func (t Task) Active() bool { return ActiveStatus(t.Status.Int()) }

// Role returns "responsible", "accomplice" or "" for userID.
func (t Task) Role(userID int64) string {
	if t.ResponsibleID.Int() == userID {
		return "responsible"
	}
	for _, a := range t.Accomplices {
		if a.Int() == userID {
			return "accomplice"
		}
	}
	return ""
}

// MyRole is Role with the fallbacks "creator" and "auditor" for tasks the
// user does not work on. Needs CreatedBy and Auditors (TaskDetail, ListTasks).
func (t Task) MyRole(userID int64) string {
	if r := t.Role(userID); r != "" {
		return r
	}
	if t.CreatedBy.Int() == userID {
		return "creator"
	}
	for _, a := range t.Auditors {
		if a.Int() == userID {
			return "auditor"
		}
	}
	return ""
}

var taskSelect = []string{"ID", "TITLE", "RESPONSIBLE_ID", "ACCOMPLICES", "CHAT_ID", "STATUS", "ACTIVITY_DATE"}

func addSelect(v url.Values) {
	for i, f := range taskSelect {
		v.Set("select["+strconv.Itoa(i)+"]", f)
	}
}

func (c *Client) TaskGet(ctx context.Context, taskID int64) (Task, error) {
	v := url.Values{"taskId": {strconv.FormatInt(taskID, 10)}}
	addSelect(v)
	return c.taskCall(ctx, "tasks.task.get", v)
}

// ErrTaskNotFound: the portal has no such task for this account. It answers
// with an empty array in place of the task object, not with an error.
var ErrTaskNotFound = errors.New("task not found or not visible to this account")

// taskCall decodes result.task of tasks.task.get; anything but an object
// there means ErrTaskNotFound.
func (c *Client) taskCall(ctx context.Context, method string, v url.Values) (Task, error) {
	var raw json.RawMessage
	if err := c.Call(ctx, method, v, &raw); err != nil {
		return Task{}, err
	}
	var out struct {
		Task json.RawMessage `json:"task"`
	}
	if !isObject(raw) || json.Unmarshal(raw, &out) != nil || !isObject(out.Task) {
		return Task{}, ErrTaskNotFound
	}
	var t Task
	err := json.Unmarshal(out.Task, &t)
	return t, err
}

// MyActiveTasks lists tasks where userID is responsible or accomplice and
// that had activity after since, newest first (one page, up to 50).
func (c *Client) MyActiveTasks(ctx context.Context, userID int64, since time.Time) ([]Task, error) {
	uid := strconv.FormatInt(userID, 10)
	v := url.Values{
		"filter[>ACTIVITY_DATE]":                    {since.Format(time.RFC3339)},
		"filter[::SUBFILTER-ROLES][::LOGIC]":        {"OR"},
		"filter[::SUBFILTER-ROLES][RESPONSIBLE_ID]": {uid},
		"filter[::SUBFILTER-ROLES][ACCOMPLICE]":     {uid},
		"order[ACTIVITY_DATE]":                      {"desc"},
	}
	addSelect(v)
	var out struct {
		Tasks []Task `json:"tasks"`
	}
	err := c.Call(ctx, "tasks.task.list", v, &out)
	return out.Tasks, err
}

var taskDetailSelect = []string{"ID", "TITLE", "DESCRIPTION", "STATUS", "PRIORITY", "DEADLINE",
	"CREATED_BY", "CREATED_DATE", "CHANGED_DATE", "CLOSED_DATE", "ACTIVITY_DATE", "RESPONSIBLE_ID",
	"ACCOMPLICES", "AUDITORS", "GROUP_ID", "STAGE_ID", "CHAT_ID"}

func addDetailSelect(v url.Values) {
	for i, f := range taskDetailSelect {
		v.Set("select["+strconv.Itoa(i)+"]", f)
	}
}

// TaskDetail is TaskGet with description, dates, people and group.
func (c *Client) TaskDetail(ctx context.Context, taskID int64) (Task, error) {
	v := url.Values{"taskId": {strconv.FormatInt(taskID, 10)}}
	addDetailSelect(v)
	v.Set("select["+strconv.Itoa(len(taskDetailSelect))+"]", "UF_TASK_WEBDAV_FILES")
	t, err := c.taskCall(ctx, "tasks.task.get", v)
	if err == nil {
		one := []Task{t}
		c.addStageTitles(ctx, one)
		t = one[0]
	}
	return t, err
}

// ErrUnknownRole is returned by ListTasks for a role it does not know.
var ErrUnknownRole = errors.New("unknown task role")

// TaskFilter selects tasks for ListTasks. Roles are OR-ed together; the
// other fields narrow the result.
type TaskFilter struct {
	UserID int64
	// Roles: "responsible", "accomplice", "auditor", "creator". Empty means
	// responsible and accomplice (the tasks the user works on).
	Roles []string
	// ActiveOnly drops completed and declined tasks (and deferred ones).
	ActiveOnly bool
	// ActivitySince keeps tasks with activity (edits, comments) after it.
	ActivitySince time.Time
	// Limit caps the result; the portal pages by 50. Default 50, at most 500.
	Limit int
}

var roleFields = map[string]string{
	"responsible": "RESPONSIBLE_ID",
	"accomplice":  "ACCOMPLICE",
	"auditor":     "AUDITOR",
	"creator":     "CREATED_BY",
}

// ListTasks returns tasks with details, most recent activity first.
//
// Each role is asked for on its own and the answers are merged: the portal's
// OR filter loses tasks once AUDITOR is among the roles (2026-12-01: 72 tasks
// for responsible or accomplice, 8 after adding auditor).
func (c *Client) ListTasks(ctx context.Context, f TaskFilter) ([]Task, error) {
	roles := f.Roles
	if len(roles) == 0 {
		roles = []string{"responsible", "accomplice"}
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	fields := make([]string, 0, len(roles))
	for _, r := range roles {
		field, ok := roleFields[r]
		if !ok {
			return nil, fmt.Errorf("%w %q", ErrUnknownRole, r)
		}
		fields = append(fields, field)
	}

	var all []Task
	seen := map[int64]bool{}
	for _, field := range fields {
		ts, err := c.listRole(ctx, f, field, limit)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			if !seen[t.ID.Int()] {
				seen[t.ID.Int()] = true
				all = append(all, t)
			}
		}
	}
	if len(fields) > 1 {
		sort.SliceStable(all, func(i, j int) bool { return activity(all[i]).After(activity(all[j])) })
	}
	if len(all) > limit {
		all = all[:limit]
	}
	c.addStageTitles(ctx, all)
	return all, nil
}

func activity(t Task) time.Time {
	at, _ := time.Parse(time.RFC3339, t.ActivityDate)
	return at
}

// listRole pages through the tasks where the user has one role.
func (c *Client) listRole(ctx context.Context, f TaskFilter, field string, limit int) ([]Task, error) {
	base := url.Values{"order[ACTIVITY_DATE]": {"desc"}}
	base.Set("filter["+field+"]", strconv.FormatInt(f.UserID, 10))
	if f.ActiveOnly {
		base.Set("filter[<REAL_STATUS]", strconv.Itoa(TaskCompleted))
	}
	if !f.ActivitySince.IsZero() {
		base.Set("filter[>ACTIVITY_DATE]", f.ActivitySince.Format(time.RFC3339))
	}
	addDetailSelect(base)

	var all []Task
	for start := 0; len(all) < limit; {
		v := url.Values{}
		for k, vs := range base {
			v[k] = vs
		}
		v.Set("start", strconv.Itoa(start))
		var out struct {
			Tasks []Task `json:"tasks"`
		}
		next, err := c.callPaged(ctx, "tasks.task.list", v, &out)
		if err != nil {
			return nil, err
		}
		all = append(all, out.Tasks...)
		if next <= start || len(out.Tasks) == 0 {
			break
		}
		start = next
	}
	return all, nil
}

// TaskURL is the task's page on the portal as seen by userID.
func (c *Client) TaskURL(userID, taskID int64) string {
	return fmt.Sprintf("%s/company/personal/user/%d/tasks/task/view/%d/", c.Portal(), userID, taskID)
}

// DialogInfo is the part of im.dialog.get used to classify chats.
type DialogInfo struct {
	ID         ID     `json:"id"`
	Name       string `json:"name"`
	Type       string `json:"type"`        // "tasksTask", "chat", "collab", ...
	EntityType string `json:"entity_type"` // "TASKS_TASK" for task chats
	EntityID   ID     `json:"entity_id"`
}

func (c *Client) DialogInfo(ctx context.Context, dialogID string) (DialogInfo, error) {
	var d DialogInfo
	err := c.Call(ctx, "im.dialog.get", vals("DIALOG_ID", dialogID), &d)
	return d, err
}

type HistoryMessage struct {
	ID       int64           `json:"id"`
	ChatID   ID              `json:"chat_id"`
	AuthorID int64           `json:"author_id"` // 0 = system message
	Date     string          `json:"date"`
	Text     string          `json:"text"`
	Unread   bool            `json:"unread"`
	Params   json.RawMessage `json:"params"`
}

type HistoryUser struct {
	ID   ID     `json:"id"`
	Name string `json:"name"`
	Bot  bool   `json:"bot"`
}

// IsBot reports whether id is a chat bot according to the history's users.
func (h History) IsBot(id int64) bool {
	for _, u := range h.Users {
		if u.ID.Int() == id {
			return u.Bot
		}
	}
	return false
}

type History struct {
	ChatID   ID               `json:"chat_id"`
	Messages []HistoryMessage `json:"messages"`
	Users    []HistoryUser    `json:"users"`
	Files    ChatFileList     `json:"files"`
}

// UserName returns the display name of id from the history's users list.
func (h History) UserName(id int64) string {
	for _, u := range h.Users {
		if u.ID.Int() == id {
			return u.Name
		}
	}
	return ""
}

// DialogHistory is DialogMessages decoded; newest messages first.
func (c *Client) DialogHistory(ctx context.Context, dialogID string, limit int) (History, error) {
	return c.DialogHistoryBefore(ctx, dialogID, limit, 0)
}

// DialogHistoryBefore pages backwards: messages older than beforeID
// (im.dialog.messages.get LAST_ID; checked on a portal), newest first.
func (c *Client) DialogHistoryBefore(ctx context.Context, dialogID string, limit int, beforeID int64) (History, error) {
	p := vals("DIALOG_ID", dialogID, "LIMIT", strconv.Itoa(limit))
	if beforeID > 0 {
		p["LAST_ID"] = []string{strconv.FormatInt(beforeID, 10)}
	}
	var h History
	err := c.Call(ctx, "im.dialog.messages.get", p, &h)
	return h, err
}

type RecentItem struct {
	ID      ID     `json:"id"` // dialog id
	Type    string `json:"type"`
	Title   string `json:"title"`
	Counter int    `json:"counter"`
	Message struct {
		ID       ID     `json:"id"`
		Text     string `json:"text"`
		Date     string `json:"date"`
		AuthorID ID     `json:"author_id"`
	} `json:"message"`
}

// RecentChats returns the user's recent dialogs (up to 200), newest first.
// Task chats are not in this list; see MyActiveTasks.
func (c *Client) RecentChats(ctx context.Context, limit int) ([]RecentItem, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	var out struct {
		Items []RecentItem `json:"items"`
	}
	err := c.Call(ctx, "im.recent.list", vals("LIMIT", strconv.Itoa(limit)), &out)
	return out.Items, err
}
