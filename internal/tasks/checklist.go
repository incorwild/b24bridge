package tasks

import (
	"context"
	"sort"

	"b24bridge/internal/bitrix"
	"b24bridge/internal/inbox"
)

// CheckItem is a checklist (at the top level) or one of its points.
type CheckItem struct {
	Title     string      `json:"title"`
	Done      bool        `json:"done"`
	Important bool        `json:"important,omitempty"`
	Items     []CheckItem `json:"items,omitempty"`
}

// ChecklistTree arranges the portal's flat rows under their parents, in the
// order the task page shows them. A row whose parent is not in the list is
// kept at the top level.
func ChecklistTree(rows []bitrix.ChecklistItem) []CheckItem {
	rows = append([]bitrix.ChecklistItem(nil), rows...)
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := rows[i].SortIndex.Int(), rows[j].SortIndex.Int(); a != b {
			return a < b
		}
		return rows[i].ID.Int() < rows[j].ID.Int()
	})
	known := map[int64]bool{}
	for _, r := range rows {
		known[r.ID.Int()] = true
	}
	children := map[int64][]bitrix.ChecklistItem{}
	for _, r := range rows {
		parent := r.ParentID.Int()
		if !known[parent] {
			parent = 0
		}
		children[parent] = append(children[parent], r)
	}
	var build func(parent int64) []CheckItem
	build = func(parent int64) []CheckItem {
		var out []CheckItem
		for _, r := range children[parent] {
			out = append(out, CheckItem{
				Title:     inbox.PlainText(r.Title),
				Done:      r.IsComplete == "Y",
				Important: r.IsImportant == "Y",
				Items:     build(r.ID.Int()),
			})
		}
		return out
	}
	return build(0)
}

// AddChecklists reads the task's checklists into v. A failure does not lose
// the task itself.
func AddChecklists(ctx context.Context, c *bitrix.Client, v *View) {
	rows, err := c.TaskChecklist(ctx, v.ID)
	if err != nil {
		v.ChecklistError = err.Error()
		return
	}
	v.Checklists = ChecklistTree(rows)
}
