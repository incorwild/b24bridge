package bitrix

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"
)

// Stage is a kanban column of a group's tasks.
type Stage struct {
	ID    ID     `json:"ID"`
	Title string `json:"TITLE"`
	Sort  ID     `json:"SORT"`
}

// TaskStages lists a group's kanban stages in board order.
func (c *Client) TaskStages(ctx context.Context, groupID int64) ([]Stage, error) {
	var raw json.RawMessage
	v := url.Values{"entityId": {strconv.FormatInt(groupID, 10)}}
	if err := c.Call(ctx, "task.stages.get", v, &raw); err != nil {
		return nil, err
	}
	// An object keyed by stage id; an empty PHP array when there are none.
	if !isObject(raw) {
		return nil, nil
	}
	var byID map[string]Stage
	if err := json.Unmarshal(raw, &byID); err != nil {
		return nil, err
	}
	out := make([]Stage, 0, len(byID))
	for _, s := range byID {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Sort.Int() != out[j].Sort.Int() {
			return out[i].Sort.Int() < out[j].Sort.Int()
		}
		return out[i].ID.Int() < out[j].ID.Int()
	})
	return out, nil
}

// MoveTaskStage puts a task into a kanban stage of its group.
func (c *Client) MoveTaskStage(ctx context.Context, taskID, stageID int64) error {
	return c.Call(ctx, "task.stages.movetask", url.Values{
		"id":      {strconv.FormatInt(taskID, 10)},
		"stageId": {strconv.FormatInt(stageID, 10)},
	}, nil)
}

// SetTaskDeadline sets the task's deadline (RFC 3339).
func (c *Client) SetTaskDeadline(ctx context.Context, taskID int64, deadline string) error {
	return c.Call(ctx, "tasks.task.update", url.Values{
		"taskId":           {strconv.FormatInt(taskID, 10)},
		"fields[DEADLINE]": {deadline},
	}, nil)
}

// Stage names change rarely; a failed lookup is retried sooner.
const (
	stageTTL      = 10 * time.Minute
	stageRetryTTL = time.Minute
)

type cachedStages struct {
	titles map[int64]string
	until  time.Time
}

// stageCache holds the stage names of groups.
type stageCache struct {
	mu     sync.Mutex
	groups map[int64]cachedStages
}

func (c *Client) stageTitles(ctx context.Context, groupID int64) map[int64]string {
	c.stages.mu.Lock()
	got, ok := c.stages.groups[groupID]
	c.stages.mu.Unlock()
	if ok && time.Now().Before(got.until) {
		return got.titles
	}
	list, err := c.TaskStages(ctx, groupID)
	next := cachedStages{titles: map[int64]string{}, until: time.Now().Add(stageTTL)}
	if err != nil {
		next = cachedStages{titles: got.titles, until: time.Now().Add(stageRetryTTL)}
	}
	for _, s := range list {
		next.titles[s.ID.Int()] = s.Title
	}
	c.stages.mu.Lock()
	defer c.stages.mu.Unlock()
	if c.stages.groups == nil {
		c.stages.groups = map[int64]cachedStages{}
	}
	c.stages.groups[groupID] = next
	return next.titles
}

// addStageTitles names each task's stage. It is extra information: when the
// portal does not tell, the title stays empty.
func (c *Client) addStageTitles(ctx context.Context, ts []Task) {
	for i := range ts {
		group, stage := ts[i].GroupID.Int(), ts[i].StageID.Int()
		if group > 0 && stage > 0 {
			ts[i].StageTitle = c.stageTitles(ctx, group)[stage]
		}
	}
}
