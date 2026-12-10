package tasks

import (
	"context"
	"strings"

	"b24bridge/internal/bitrix"
)

// FileRef is a file of a task: attached to the task itself ("task") or sent to
// its chat ("chat"). ID is the Drive file id: GET /file/{id} and the file_get
// tool download it.
type FileRef struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size,omitempty"`
	From     string `json:"from"` // task | chat
	AuthorID int64  `json:"author_id,omitempty"`
	Date     string `json:"date,omitempty"`
}

// FileAPI is what listing a task's files needs.
type FileAPI interface {
	TaskAttachments(ctx context.Context, t bitrix.Task) ([]bitrix.DiskFile, error)
	ChatFiles(ctx context.Context, chatID int64) ([]bitrix.DiskFile, error)
}

// AddFiles lists the task's attachments and the files of its chat into v.
// What could not be read is said in FilesError, and the rest is kept.
func AddFiles(ctx context.Context, c FileAPI, t bitrix.Task, v *View) {
	var errs []string
	seen := map[int64]bool{}
	add := func(fs []bitrix.DiskFile, from string) {
		for _, f := range fs {
			id := f.ID.Int()
			if id == 0 || seen[id] {
				continue
			}
			seen[id] = true
			v.Files = append(v.Files, FileRef{ID: id, Name: f.Name, Size: f.Size.Int(), From: from,
				AuthorID: f.CreatedBy.Int(), Date: f.CreateTime})
		}
	}
	fs, err := c.TaskAttachments(ctx, t)
	add(fs, "task")
	if err != nil {
		errs = append(errs, err.Error())
	}
	if chat := t.ChatID.Int(); chat > 0 {
		fs, err := c.ChatFiles(ctx, chat)
		add(fs, "chat")
		if err != nil {
			errs = append(errs, err.Error())
		}
	}
	v.FilesError = strings.Join(errs, "; ")
}
