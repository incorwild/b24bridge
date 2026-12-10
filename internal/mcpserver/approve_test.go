package mcpserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"b24bridge/internal/inbox"
	"b24bridge/internal/tasks"
)

func toolList(t *testing.T, h http.Handler) string {
	t.Helper()
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Body.String()
}

// callToolErr calls a tool that is expected to refuse and returns its text.
func callToolErr(t *testing.T, h http.Handler, name, args string) string {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"isError":true`) {
		t.Fatalf("%s did not refuse: %s", name, w.Body.String())
	}
	return w.Body.String()
}

func writeList() []string {
	sentMu.Lock()
	defer sentMu.Unlock()
	return append([]string(nil), writes...)
}

var approvalTools = []string{"draft_send", "draft_reject", "task_deadline_set", "task_result_post"}

func withApprovals(t *testing.T) (http.Handler, *inbox.Inbox) {
	cal, err := tasks.ParseCalendar("", "")
	if err != nil {
		t.Fatal(err)
	}
	return newHandlerDeps(t, false, func(d *Deps) {
		d.Approvals, d.Calendar = true, cal
		d.Results = &tasks.ResultPoster{API: d.B24, Store: d.Inbox.Store}
		d.Inbox.NoSelfChat = true
	})
}

func TestApprovalToolsAreOffByDefault(t *testing.T) {
	list := toolList(t, newHandler(t))
	for _, name := range approvalTools {
		if strings.Contains(list, `"`+name+`"`) {
			t.Fatalf("%s is offered without AGENT_APPROVALS", name)
		}
	}
	h, _ := withApprovals(t)
	list = toolList(t, h)
	for _, name := range approvalTools {
		if !strings.Contains(list, `"`+name+`"`) {
			t.Fatalf("%s is missing", name)
		}
	}
	if !strings.Contains(list, "Never call it in a run started by a webhook") {
		t.Fatal("the owner-only rule is not in the descriptions")
	}
}

// The draft goes out as saved, and nothing is announced in the self chat.
func TestDraftSendSendsTheSavedDraftOnce(t *testing.T) {
	h, _ := withApprovals(t)
	d := callTool(t, h, "propose_reply", `{"dialog_id":"88","text":"Завтра до 12 пришлю"}`)
	if len(sentList()) != 0 {
		t.Fatalf("a draft was announced or sent: %q", sentList())
	}
	id := int(d["id"].(float64))
	callTool(t, h, "draft_send", fmt.Sprintf(`{"draft_id":%d}`, id))
	if got := sentList(); !slices.Equal(got, []string{"88|Завтра до 12 пришлю"}) {
		t.Fatalf("sent %q", got)
	}
	if msg := callToolErr(t, h, "draft_send", fmt.Sprintf(`{"draft_id":%d}`, id)); !strings.Contains(msg, "already handled") {
		t.Fatalf("second send: %s", msg)
	}
	if len(sentList()) != 1 {
		t.Fatalf("sent twice: %q", sentList())
	}
}

func TestDraftRejectSendsNothing(t *testing.T) {
	h, in := withApprovals(t)
	d := callTool(t, h, "propose_reply", `{"dialog_id":"88","text":"x"}`)
	id := int64(d["id"].(float64))
	callTool(t, h, "draft_reject", fmt.Sprintf(`{"draft_id":%d}`, id))
	got, err := in.Store.GetDraft(t.Context(), id)
	if err != nil || got.Status != "rejected" || len(sentList()) != 0 {
		t.Fatalf("draft %+v %v, sent %q", got, err, sentList())
	}
}

func TestDeadlineSetNeedsASavedEstimateAndTheShownDate(t *testing.T) {
	h, in := withApprovals(t)
	if msg := callToolErr(t, h, "task_deadline_set", `{"task_id":5314,"deadline":"2030-01-01T19:00:00+03:00"}`); !strings.Contains(msg, "task_estimate first") {
		t.Fatalf("without estimate: %s", msg)
	}
	e := callTool(t, h, "task_estimate", `{"task_id":5314,"hours":12}`)
	shown := e["deadline"].(string)
	// Another date than the one shown writes nothing.
	res := callTool(t, h, "task_deadline_set", `{"task_id":5314,"deadline":"2030-01-01T19:00:00+03:00"}`)
	if res["set"] == true || len(writeList()) != 0 {
		t.Fatalf("set with another date: %v %q", res, writeList())
	}
	res = callTool(t, h, "task_deadline_set", fmt.Sprintf(`{"task_id":5314,"deadline":%q}`, shown))
	if res["set"] != true || !slices.Equal(writeList(), []string{"tasks.task.update"}) {
		t.Fatalf("not set: %v %q", res, writeList())
	}
	if _, found, _ := in.Store.Estimate(t.Context(), 5314); found {
		t.Fatal("the estimate is still waiting")
	}
}

func TestResultPostWritesTheSavedResultOnce(t *testing.T) {
	h, _ := withApprovals(t)
	if msg := callToolErr(t, h, "task_result_post", `{"task_id":5314}`); !strings.Contains(msg, "save the result") {
		t.Fatalf("without a result: %s", msg)
	}
	callTool(t, h, "task_result", `{"task_id":5314,"summary":"GET /menu: building_id"}`)
	callToolNoStruct(t, h, "task_result_post", `{"task_id":5314}`)
	if got := writeList(); !slices.Equal(got, []string{"task.commentitem.add", "tasks.task.result.addFromComment"}) {
		t.Fatalf("writes %q", got)
	}
	if msg := callToolErr(t, h, "task_result_post", `{"task_id":5314}`); !strings.Contains(msg, "already in the task") {
		t.Fatalf("second post: %s", msg)
	}
}

// callToolNoStruct calls a tool that answers with text only.
func callToolNoStruct(t *testing.T, h http.Handler, name, args string) {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), `"isError":true`) {
		t.Fatalf("%s: %s", name, w.Body.String())
	}
}

func TestTaskTakeRecordsTheLinkOnlyWithABot(t *testing.T) {
	if strings.Contains(toolList(t, newHandler(t)), `"task_take"`) {
		t.Fatal("task_take is offered without a bot")
	}
	var told []inbox.BotLink
	h, in := newHandlerDeps(t, false, func(d *Deps) {
		d.BotName = "Иншкола"
		d.OnTake = func(l inbox.BotLink) { told = append(told, l) }
	})
	callToolNoStruct(t, h, "task_take", `{"task_id":5314}`)
	links, err := in.Store.BotLinks(t.Context())
	if err != nil || len(links) != 1 || links[0].TaskID != 5314 || links[0].By != "bot" || links[0].Bot != "Иншкола" || len(told) != 1 {
		t.Fatalf("links %+v %v, told %d", links, err, len(told))
	}
	// Another bot on the same server names itself.
	callToolNoStruct(t, h, "task_take", `{"task_id":5314,"bot":"  Разработчик\n"}`)
	links, _ = in.Store.BotLinks(t.Context())
	if len(links) != 1 || links[0].Bot != "Разработчик" || len(told) != 2 || told[1].Bot != "Разработчик" {
		t.Fatalf("named: %+v, told %+v", links, told)
	}
	callToolErr(t, h, "task_take", fmt.Sprintf(`{"task_id":5314,"bot":%q}`, strings.Repeat("я", 65)))
}

// The approval wording replaces a sentence of the instructions: if that
// sentence changes, the replacement must not quietly stop happening.
func TestApprovalsChangeTheInstructions(t *testing.T) {
	if !strings.Contains(instructions, approveInSelfChat) {
		t.Fatal("instructions no longer have the sentence that approvals replace")
	}
	if got := instructionsFor(Deps{Approvals: true}); strings.Contains(got, approveInSelfChat) || !strings.Contains(got, approveHere) {
		t.Fatalf("approvals: %q", got)
	}
}
