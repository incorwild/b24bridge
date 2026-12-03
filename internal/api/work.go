package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"b24bridge/internal/bitrix"
	"b24bridge/internal/tasks"
)

// work is what task changes are written through.
func (s *Server) work() tasks.WorkAPI {
	if s.Work != nil {
		return s.Work
	}
	return s.B24
}

func writeWorkErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, tasks.ErrBadRequest):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, bitrix.ErrTaskNotFound):
		writeErr(w, http.StatusNotFound, err.Error())
	default:
		writeB24Err(w, err)
	}
}

// POST /task/{id}/stage {"names":["бэкенд/в работе","бэк/в работе","в работе"]} moves the task
// to the first of these stages its group has. Empty names take the defaults.
func (s *Server) taskStage(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Names []string `json:"names"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be {"names": ["в работе"]} or {}`)
		return
	}
	res, err := tasks.StartStage(r.Context(), s.work(), id, req.Names)
	if err != nil {
		writeWorkErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// GET /task/{id}/deadline?hours=12 shows what deadline an estimate gives.
func (s *Server) taskEstimate(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	hours, err := strconv.ParseFloat(r.URL.Query().Get("hours"), 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "hours must be a number")
		return
	}
	e, err := tasks.EstimateDeadline(r.Context(), s.B24, s.Calendar, id, hours)
	if err != nil {
		writeWorkErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

// GET /task/{id}/estimate returns the agent's proposal waiting for the user,
// with the deadline it gives today: {"estimate": null} when there is none.
func (s *Server) taskProposal(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	p, found, err := s.Inbox.Store.Estimate(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found {
		writeJSON(w, http.StatusOK, map[string]any{"estimate": nil})
		return
	}
	preview, err := tasks.EstimateDeadline(r.Context(), s.B24, s.Calendar, id, p.Hours)
	if err != nil {
		writeWorkErr(w, err)
		return
	}
	if !preview.CanSet {
		// Someone set the deadline, or the task closed: the proposal is moot.
		if err := s.Inbox.Store.DeleteEstimate(r.Context(), id); err != nil {
			slog.Warn("tasks: forget estimate", "task_id", id, "err", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"estimate": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"estimate": p, "preview": preview})
}

// POST /task/{id}/deadline {"hours":12} sets it, unless one is already set.
func (s *Server) taskSetDeadline(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Hours float64 `json:"hours"`
		// Deadline the user was shown; another computed date writes nothing.
		Deadline string `json:"deadline"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be {"hours": 12}`)
		return
	}
	e, err := tasks.SetDeadline(r.Context(), s.work(), s.Calendar, id, req.Hours, req.Deadline)
	if err != nil {
		writeWorkErr(w, err)
		return
	}
	if e.Set && s.Inbox != nil {
		if err := s.Inbox.Store.DeleteEstimate(r.Context(), id); err != nil {
			slog.Warn("tasks: forget estimate", "task_id", id, "err", err)
		}
	}
	writeJSON(w, http.StatusOK, e)
}

// GET /task/{id}/result returns what was saved for the task, or null.
func (s *Server) taskResultGet(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	res, found, err := s.Inbox.Store.Result(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !found {
		writeJSON(w, http.StatusOK, map[string]any{"result": nil})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

// POST /task/{id}/result {"text":"…"} is the user's own text for the result.
func (s *Server) taskResultSave(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Text   string `json:"text"`
		Branch string `json:"branch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be {"text": "…"}`)
		return
	}
	text := strings.TrimSpace(req.Text)
	if len([]rune(text)) > 6000 {
		writeErr(w, http.StatusBadRequest, "text is longer than 6000 characters")
		return
	}
	if text == "" {
		writeErr(w, http.StatusBadRequest, "text is empty")
		return
	}
	if err := s.Inbox.Store.SaveResult(r.Context(), id, text, strings.TrimSpace(req.Branch), "user"); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	res, _, _ := s.Inbox.Store.Result(r.Context(), id)
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

// resultView is an entry of Bitrix24's own result block as the API shows it.
type resultView struct {
	ID        int64  `json:"id"`
	CreatedBy int64  `json:"created_by"`
	CreatedAt string `json:"created_at"`
	Text      string `json:"text"`
}

// GET /task/{id}/results lists the task's own "Результат" block in Bitrix24.
func (s *Server) taskResultsList(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	items, err := s.B24.TaskResults(r.Context(), id)
	if err != nil {
		writeWorkErr(w, err)
		return
	}
	out := make([]resultView, 0, len(items))
	for _, it := range items {
		out = append(out, resultView{ID: it.ID.Int(), CreatedBy: it.CreatedBy.Int(), CreatedAt: it.CreatedAt, Text: bitrix.PlainBB(it.Text)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": out, "me": s.B24.UserID()})
}

// POST /task/{id}/results {"text":"…"} writes text into Bitrix24's "Результат"
// block of the task: the saved text of the task when no text is given.
func (s *Server) taskResultsAdd(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, `body must be {"text": "…"}`)
		return
	}
	text := strings.TrimSpace(req.Text)
	if text == "" {
		saved, found, err := s.Inbox.Store.Result(r.Context(), id)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		if !found {
			writeErr(w, http.StatusBadRequest, "no text: give it, or save the result of the task first")
			return
		}
		text = saved.Text
	}
	if len([]rune(text)) > 6000 {
		writeErr(w, http.StatusBadRequest, "text is longer than 6000 characters")
		return
	}
	t, err := s.B24.TaskDetail(r.Context(), id)
	if err != nil {
		writeWorkErr(w, err)
		return
	}
	if !t.Active() {
		writeErr(w, http.StatusConflict, "the task is closed")
		return
	}
	// One write at a time: a double press must not post two comments.
	s.resultMu.Lock()
	defer s.resultMu.Unlock()
	if saved, found, _ := s.Inbox.Store.Result(r.Context(), id); found && saved.PostedAt != "" && saved.Text == text {
		writeErr(w, http.StatusConflict, "this text is already in the task's result block")
		return
	}
	key := strconv.FormatInt(id, 10) + "|" + text
	commentID := s.halfDone[key]
	if commentID == 0 {
		var err error
		if commentID, err = s.B24.PostResultComment(r.Context(), id, text); err != nil {
			writeB24Err(w, err)
			return
		}
	}
	if err := s.B24.MarkResultComment(r.Context(), commentID); err != nil {
		// The comment is there: the next try marks it rather than posting again.
		if s.halfDone == nil {
			s.halfDone = map[string]int64{}
		}
		s.halfDone[key] = commentID
		writeB24Err(w, err)
		return
	}
	delete(s.halfDone, key)
	if err := s.Inbox.Store.SaveResult(r.Context(), id, text, "", "user"); err == nil {
		_ = s.Inbox.Store.MarkResultPosted(r.Context(), id)
	}
	writeJSON(w, http.StatusOK, map[string]any{"comment_id": commentID})
}
