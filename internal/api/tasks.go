package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"b24bridge/internal/bitrix"
	"b24bridge/internal/tasks"
)

func (s *Server) view(t bitrix.Task) tasks.View {
	me := s.B24.UserID()
	return tasks.ViewOf(t, me, s.B24.TaskURL(me, t.ID.Int()))
}

// tasksLimit: the default is 50, the most is 200 (a task carries its
// description, so pages stay small).
func tasksLimit(r *http.Request) int {
	return min(queryInt(r, "limit", 50), 200)
}

// GET /tasks?roles=responsible,accomplice&status=active|all&since=RFC3339&limit=50
func (s *Server) tasksList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := bitrix.TaskFilter{UserID: s.B24.UserID(), ActiveOnly: q.Get("status") != "all", Limit: tasksLimit(r)}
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
		if errors.Is(err, bitrix.ErrUnknownRole) {
			writeErr(w, http.StatusBadRequest, err.Error()+"; use responsible, accomplice, auditor, creator")
			return
		}
		writeB24Err(w, err)
		return
	}
	out := make([]tasks.View, 0, len(ts))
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
	if errors.Is(err, bitrix.ErrTaskNotFound) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		writeB24Err(w, err)
		return
	}
	v := s.view(t)
	tasks.AddChecklists(r.Context(), s.B24, &v)
	tasks.AddFiles(r.Context(), s.B24, t, &v)
	writeJSON(w, http.StatusOK, v)
}
