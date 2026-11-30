package api

import (
	"net/http"
	"strings"
	"time"

	"b24bridge/internal/bitrix"
	"b24bridge/internal/inbox"
)

// taskView is a task as the API returns it: the portal's fields plus a
// status word, the account's role, the page URL and a plain-text description.
type taskView struct {
	bitrix.Task
	StatusName      string `json:"status_name"`
	MyRole          string `json:"my_role,omitempty"`
	URL             string `json:"url"`
	DescriptionText string `json:"description_text,omitempty"`
}

func (s *Server) view(t bitrix.Task) taskView {
	me := s.B24.UserID()
	role := t.Role(me)
	if role == "" {
		switch {
		case t.CreatedBy.Int() == me:
			role = "creator"
		default:
			for _, a := range t.Auditors {
				if a.Int() == me {
					role = "auditor"
				}
			}
		}
	}
	return taskView{
		Task:            t,
		StatusName:      bitrix.StatusName(t.Status.Int()),
		MyRole:          role,
		URL:             s.B24.TaskURL(me, t.ID.Int()),
		DescriptionText: inbox.PlainText(t.Description),
	}
}

// GET /tasks?roles=responsible,accomplice&status=active|all&since=RFC3339&limit=50
func (s *Server) tasksList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := bitrix.TaskFilter{UserID: s.B24.UserID(), ActiveOnly: q.Get("status") != "all", Limit: queryInt(r, "limit", 50)}
	if v := q.Get("roles"); v != "" {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				f.Roles = append(f.Roles, p)
			}
		}
	}
	if v := q.Get("since"); v != "" {
		t, err := time.Parse(time.RFC3339, v)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "since must be RFC 3339, e.g. 2026-11-30T10:00:00Z")
			return
		}
		f.ActivitySince = t
	}
	ts, err := s.B24.ListTasks(r.Context(), f)
	if err != nil {
		if strings.HasPrefix(err.Error(), "unknown task role") {
			writeErr(w, http.StatusBadRequest, err.Error()+"; use responsible, accomplice, auditor, creator")
			return
		}
		writeB24Err(w, err)
		return
	}
	out := make([]taskView, 0, len(ts))
	for _, t := range ts {
		out = append(out, s.view(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": out, "user_id": s.B24.UserID(), "portal": s.B24.Portal()})
}

// GET /task/{id}
func (s *Server) taskGet(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	t, err := s.B24.TaskDetail(r.Context(), id)
	if err != nil {
		writeB24Err(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.view(t))
}
