package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"b24bridge/internal/orcabot"
	"b24bridge/internal/tasks"
)

// Bot hands messages to a bot in Orca on this computer.
type Bot interface {
	Deliver(ctx context.Context, m orcabot.Message) error
}

// GET /bot says which bot tasks can be handed to ("" when none) and which
// tasks it has.
func (s *Server) botInfo(w http.ResponseWriter, r *http.Request) {
	links, err := s.Inbox.Store.BotLinks(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	byTask := map[string]any{}
	for _, l := range links {
		byTask[strconv.FormatInt(l.TaskID, 10)] = l
	}
	name := ""
	if s.Bot != nil {
		name = s.BotName
	}
	writeJSON(w, http.StatusOK, map[string]any{"name": name, "tasks": byTask})
}

// POST /task/{id}/bot {"note":"…"} hands the task to the bot. Only a press in
// the panel is meant to reach this.
func (s *Server) taskToBot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt(w, r, "id")
	if !ok {
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, `body must be {} or {"note": "…"}`)
		return
	}
	if s.Bot == nil {
		writeErr(w, http.StatusConflict, "no bot: set ORCA_BOT on the bridge")
		return
	}
	t, err := s.B24.TaskDetail(r.Context(), id)
	if err != nil {
		writeWorkErr(w, err)
		return
	}
	view := tasks.ViewOf(t, s.B24.UserID(), s.B24.TaskURL(s.B24.UserID(), id))
	// A caller that gives up must not cut the send halfway.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 90*time.Second)
	defer cancel()
	if err := s.Bot.Deliver(ctx, orcabot.ForHandoff(view, req.Note)); err != nil {
		writeErr(w, http.StatusBadGateway, "не передано боту: "+err.Error())
		return
	}
	link, err := s.Inbox.Store.SaveBotLink(ctx, id, s.BotName, "panel")
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "передано боту, но связь не записана: "+err.Error())
		return
	}
	if s.Events != nil {
		s.Events.Publish("task.bot", link)
	}
	writeJSON(w, http.StatusOK, link)
}
