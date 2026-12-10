package mcpserver

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"b24bridge/internal/inbox"

	"b24bridge/internal/bitrix"
)

var (
	sentMu    sync.Mutex
	sent      []string
	writes    []string // task writes: deadline, result comment, result mark
	failTasks bool
)

// fakePortal serves /online/ and the REST methods the read tools use. The
// dialog "88" has messages 1..120; LAST_ID pages backwards like the real API.
func fakePortal(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/online/", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `BX.message({'bitrix_sessid':'abc123','USER_ID':'54'})`)
	})
	mux.HandleFunc("/rest/download.json", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/storage/501", http.StatusFound)
	})
	mux.HandleFunc("/storage/501", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", `attachment; filename*=UTF-8''%D0%A2%D0%97.txt`)
		fmt.Fprint(w, "сделать API")
	})
	mux.HandleFunc("/disk/downloadFile/502/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Write(pngPixel)
	})
	mux.HandleFunc("/rest/", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		switch strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/rest/"), ".json") {
		case "im.dialog.messages.get":
			limit, _ := strconv.Atoi(r.PostForm.Get("LIMIT"))
			last, _ := strconv.Atoi(r.PostForm.Get("LAST_ID"))
			top := 120
			if last > 0 {
				top = last - 1
			}
			var msgs []map[string]any
			for id := top; id >= 1 && len(msgs) < limit; id-- {
				author := 88
				if id%3 == 0 {
					author = 54
				}
				params := map[string]any{}
				if id == 120 {
					params["FILE_ID"] = []string{"502"}
				}
				msgs = append(msgs, map[string]any{"id": id, "author_id": author, "date": "2026-11-20T10:00:00+03:00",
					"text": fmt.Sprintf("m%d [b]x[/b]", id), "params": params})
			}
			// The portal sends files as an object keyed by id.
			json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"chat_id": 1, "messages": msgs,
				"users": []map[string]any{{"id": 88, "name": "Коллега"}, {"id": 54, "name": "Я"}},
				"files": map[string]any{"502": map[string]any{"id": 502, "name": "скрин.png", "type": "image", "size": 68}}}})
		case "im.recent.list":
			fmt.Fprint(w, `{"result":{"items":[
			 {"id":"88","type":"user","title":"Коллега Иванов","counter":2,"message":{"id":120,"text":"[b]привет[/b]","date":"2026-11-20T10:00:00+03:00","author_id":88}},
			 {"id":"chat100","type":"chat","title":"Общий","counter":0,"message":{"id":5,"text":"x","date":"2026-11-19T10:00:00+03:00","author_id":20}}]}}`)
		case "im.message.add":
			sentMu.Lock()
			sent = append(sent, r.PostForm.Get("DIALOG_ID")+"|"+r.PostForm.Get("MESSAGE"))
			sentMu.Unlock()
			fmt.Fprint(w, `{"result":900}`)
		case "tasks.task.update", "task.commentitem.add", "tasks.task.result.addFromComment":
			sentMu.Lock()
			writes = append(writes, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/rest/"), ".json"))
			sentMu.Unlock()
			if strings.Contains(r.URL.Path, "commentitem") {
				fmt.Fprint(w, `{"result":777}`)
				return
			}
			fmt.Fprint(w, `{"result":true}`)
		case "im.dialog.read":
			fmt.Fprint(w, `{"result":{"chatId":1,"dialogId":"88","lastId":120,"counter":0}}`)
		case "im.dialog.get":
			fmt.Fprint(w, `{"result":{"name":"Коллега","type":"user"}}`)
		case "task.checklistitem.getlist":
			fmt.Fprint(w, `{"result":[{"ID":"1","PARENT_ID":0,"TITLE":"Чек-лист 1","SORT_INDEX":"0","IS_COMPLETE":"N"},{"ID":"2","PARENT_ID":"1","TITLE":"[b]пункт[/b]","SORT_INDEX":"0","IS_COMPLETE":"Y"}]}`)
		case "tasks.task.get":
			fmt.Fprint(w, `{"result":{"task":{"id":"5314","title":"Отчёт","responsibleId":"20","accomplices":["54"],"chatId":5986,"status":"3","ufTaskWebdavFiles":["11"]}}}`)
		case "disk.attachedObject.get":
			fmt.Fprint(w, `{"result":{"ID":"11","OBJECT_ID":"501","NAME":"ТЗ.txt","SIZE":"12","CREATED_BY":"20","CREATE_TIME":"2026-11-20T09:00:00+03:00"}}`)
		case "im.disk.folder.get":
			fmt.Fprint(w, `{"result":{"ID":77}}`)
		case "disk.folder.getchildren":
			fmt.Fprint(w, `{"result":[{"ID":"502","NAME":"скрин.png","TYPE":"file","SIZE":"68","CREATED_BY":"88"},{"ID":"9","NAME":"папка","TYPE":"folder"},{"ID":"501","NAME":"ТЗ.txt","TYPE":"file"}]}`)
		case "disk.file.get":
			switch r.PostForm.Get("id") {
			case "501":
				fmt.Fprintf(w, `{"result":{"ID":"501","NAME":"ТЗ.txt","SIZE":"12","DOWNLOAD_URL":"http://%s/rest/download.json?token=x"}}`, r.Host)
			case "502":
				fmt.Fprint(w, `{"result":{"ID":"502","NAME":"скрин.png","SIZE":"68","DOWNLOAD_URL":"https://elsewhere.example/x"}}`)
			default:
				fmt.Fprint(w, `{"error":"ERROR_NOT_FOUND","error_description":"no file"}`)
			}
		case "tasks.task.list":
			if failTasks {
				fmt.Fprint(w, `{"error":"ACCESS_DENIED","error_description":"tasks off"}`)
				return
			}
			fmt.Fprint(w, `{"result":{"tasks":[{"id":"5314","title":"Отчёт для Иванова","responsibleId":"54","accomplices":[],"chatId":"5986","activityDate":"2026-11-20T09:00:00+03:00"}]}}`)
		default:
			fmt.Fprint(w, `{"error":"ERROR_METHOD_NOT_FOUND","error_description":"x"}`)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func callTool(t *testing.T, h http.Handler, name string, args string) map[string]any {
	t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, name, args)
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var resp struct {
		Result struct {
			IsError           bool             `json:"isError"`
			Content           []map[string]any `json:"content"`
			StructuredContent map[string]any   `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%s: %v: %s", name, err, w.Body.String())
	}
	if resp.Result.IsError {
		t.Fatalf("%s returned error: %v", name, resp.Result.Content)
	}
	// Agents that read only the text must get the same data.
	if sc := resp.Result.StructuredContent; sc != nil {
		text, _ := resp.Result.Content[0]["text"].(string)
		var fromText map[string]any
		_, data, _ := strings.Cut(text, "\n")
		if err := json.Unmarshal([]byte(data), &fromText); err != nil || !reflect.DeepEqual(fromText, sc) {
			t.Fatalf("%s: the text does not carry the data: %q", name, text)
		}
	}
	return resp.Result.StructuredContent
}

func newHandler(t *testing.T) http.Handler {
	h, _ := newHandlerWith(t, false)
	return h
}

func newHandlerWith(t *testing.T, direct bool) (http.Handler, *inbox.Inbox) {
	return newHandlerDeps(t, direct, nil)
}

func newHandlerDeps(t *testing.T, direct bool, tune func(*Deps)) (http.Handler, *inbox.Inbox) {
	sentMu.Lock()
	sent, writes, failTasks = nil, nil, false
	sentMu.Unlock()
	srv := fakePortal(t)
	c, err := bitrix.New(bitrix.Options{Portal: srv.URL, Cookie: "PHPSESSID=x", MinInterval: -1})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RefreshSession(t.Context()); err != nil {
		t.Fatal(err)
	}
	st, err := inbox.Open(t.TempDir() + "/inbox.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	in := inbox.New(st, c, c.UserID)
	d := Deps{B24: c, Inbox: in, DirectSend: direct}
	if tune != nil {
		tune(&d)
	}
	return Handler(d), in
}

func sentList() []string {
	sentMu.Lock()
	defer sentMu.Unlock()
	return append([]string(nil), sent...)
}

func ids(res map[string]any) []int {
	var out []int
	for _, m := range res["messages"].([]any) {
		out = append(out, int(m.(map[string]any)["id"].(float64)))
	}
	return out
}

func TestChatHistoryPagingAndNumericDialog(t *testing.T) {
	h := newHandler(t)

	// dialog_id as a number, as models often send it.
	res := callTool(t, h, "chat_history", `{"dialog_id": 88, "limit": 5}`)
	if got := fmt.Sprint(ids(res)); got != "[116 117 118 119 120]" {
		t.Fatalf("latest page oldest-first: %s", got)
	}
	if res["has_more"] != true || res["next_before_id"].(float64) != 116 {
		t.Fatalf("paging fields: %v %v", res["has_more"], res["next_before_id"])
	}
	msgs := res["messages"].([]any)
	first := msgs[0].(map[string]any)
	if first["text"] != "m116 x" || first["author"] != "Коллега" {
		t.Fatalf("message rendering: %v", first)
	}
	if msgs[1].(map[string]any)["from_me"] != true { // 117 = 3*39: written by the user
		t.Fatalf("from_me: %v", msgs[1])
	}

	// Next page continues without overlap.
	res = callTool(t, h, "chat_history", `{"dialog_id": "88", "limit": 5, "before_id": 116}`)
	if got := fmt.Sprint(ids(res)); got != "[111 112 113 114 115]" {
		t.Fatalf("second page: %s", got)
	}

	// Large limits span several API pages.
	res = callTool(t, h, "chat_history", `{"dialog_id": "88", "limit": 200}`)
	if n := len(ids(res)); n != 120 || res["has_more"] != false {
		t.Fatalf("whole dialog: %d messages, has_more=%v", n, res["has_more"])
	}
}

func TestChatsList(t *testing.T) {
	h := newHandler(t)
	res := callTool(t, h, "chats_list", `{}`)
	chats := res["chats"].([]any)
	if len(chats) != 3 {
		t.Fatalf("recent + task chats: %v", chats)
	}
	task := chats[2].(map[string]any)
	if task["dialog_id"] != "chat5986" || task["type"] != "task" || task["task_role"] != "responsible" {
		t.Fatalf("task chat: %v", task)
	}
	if chats[0].(map[string]any)["last_message"] != "привет" {
		t.Fatalf("last message: %v", chats[0])
	}

	res = callTool(t, h, "chats_list", `{"query": "иванов"}`)
	if n := len(res["chats"].([]any)); n != 2 {
		t.Fatalf("query matches person and task: %d", n)
	}
	res = callTool(t, h, "chats_list", `{"unread_only": true}`)
	if n := len(res["chats"].([]any)); n != 1 {
		t.Fatalf("unread only: %d", n)
	}
}

func listTools(t *testing.T, h http.Handler) []string {
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var resp struct {
		Result struct {
			Tools []struct{ Name string } `json:"tools"`
		} `json:"result"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	var names []string
	for _, tl := range resp.Result.Tools {
		names = append(names, tl.Name)
	}
	return names
}

func TestSendMessageOnlyInDirectMode(t *testing.T) {
	h, _ := newHandlerWith(t, false)
	for _, n := range listTools(t, h) {
		if n == "send_message" {
			t.Fatal("send_message must not exist without AGENT_SEND_MODE=direct")
		}
	}
	h, _ = newHandlerWith(t, true)
	res := callTool(t, h, "send_message", `{"dialog_id": 88, "text": "сразу"}`)
	_ = res
	if got := sentList(); len(got) != 1 || got[0] != "88|сразу" {
		t.Fatalf("direct send: %v", got)
	}
}

func TestInboxDraftAndReadTools(t *testing.T) {
	h, in := newHandlerWith(t, false)
	ctx := t.Context()
	for i, text := range []string{"привет", "когда отчёт?"} {
		ev := bitrix.Event{Event: bitrix.EvMessage, Payload: bitrix.Payload{MessageID: int64(200 + i), DialogID: "88", SenderID: 88, Text: text}}
		if err := in.Handle(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	res := callTool(t, h, "inbox_list", `{}`)
	items := res["items"].([]any)
	if len(items) != 2 {
		t.Fatalf("inbox_list: %v", res)
	}
	last := items[1].(map[string]any)["id"].(float64)

	// Numeric dialog_id and inbox_id, as a model would send them.
	res = callTool(t, h, "propose_reply", fmt.Sprintf(`{"dialog_id": 88, "text": "Завтра", "inbox_id": %v}`, last))
	if res["status"] != "pending" {
		t.Fatalf("propose_reply: %v", res)
	}
	got := sentList()
	if len(got) != 1 || !strings.HasPrefix(got[0], "54|🤖 Черновик") {
		t.Fatalf("draft must go to the self chat only: %v", got)
	}
	res = callTool(t, h, "drafts_list", `{"status": "pending"}`)
	if len(res["drafts"].([]any)) != 1 {
		t.Fatalf("drafts_list: %v", res)
	}

	first := items[0].(map[string]any)["id"].(float64)
	callTool(t, h, "inbox_done", fmt.Sprintf(`{"ids": "%v"}`, first))
	if res = callTool(t, h, "inbox_list", `{}`); len(res["items"].([]any)) != 1 {
		t.Fatalf("after inbox_done: %v", res)
	}
	if res = callTool(t, h, "inbox_list", `{"status": "all"}`); len(res["items"].([]any)) != 2 {
		t.Fatalf("status=all: %v", res)
	}

	if res = callTool(t, h, "mark_read", `{"dialog_id": "88"}`); res["lastId"].(float64) != 120 {
		t.Fatalf("mark_read: %v", res)
	}
	res = callTool(t, h, "task_get", `{"task_id": 5314}`)
	if res["my_role"] != "accomplice" || !strings.HasSuffix(res["url"].(string), "/task/view/5314/") {
		t.Fatalf("task_get: %v", res)
	}
}

func TestChatsListReportsTaskFailure(t *testing.T) {
	h := newHandler(t)
	failTasks = true
	res := callTool(t, h, "chats_list", `{}`)
	if len(res["chats"].([]any)) != 2 || !strings.Contains(fmt.Sprint(res["warning"]), "tasks off") {
		t.Fatalf("expected recent chats plus a warning: %v", res)
	}
}

func TestToolErrors(t *testing.T) {
	h := newHandler(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"chat_history","arguments":{}}}`
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"isError":true`) || !strings.Contains(w.Body.String(), "dialog_id is required") {
		t.Fatalf("missing dialog_id should be a tool error: %s", w.Body.String())
	}
}

func TestTaskEstimateProposesOnly(t *testing.T) {
	h, in := newHandlerWith(t, false)
	out := callTool(t, h, "task_estimate", `{"task_id":5314,"hours":12,"breakdown":" api 8, tests 4 "}`)
	if out["days"] != float64(2) || out["set"] != false {
		t.Fatalf("%v", out)
	}
	p, ok, err := in.Store.Estimate(t.Context(), 5314)
	if err != nil || !ok || p.Hours != 12 || p.Note != "api 8, tests 4" {
		t.Fatalf("saved %+v %v %v", p, ok, err)
	}
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), "task_set_deadline") || !strings.Contains(w.Body.String(), "task_estimate") {
		t.Fatalf("tools: %s", w.Body.String())
	}
}

func TestTaskEstimateWithoutInboxIsAnError(t *testing.T) {
	h := Handler(Deps{B24: nil, Inbox: nil})
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"task_estimate","arguments":{"task_id":1,"hours":8}}}`
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), "inbox database") {
		t.Fatalf("%s", w.Body.String())
	}
}

func TestTaskResultIsSavedAndAnnounced(t *testing.T) {
	var got []string
	h, in := newHandlerDeps(t, false, func(d *Deps) {
		d.OnResult = func(r inbox.Result, title string) {
			got = append(got, fmt.Sprintf("%d|%s|%s|%s|%s", r.TaskID, title, r.Branch, r.By, r.Text))
		}
	})
	callTool(t, h, "task_result", `{"task_id":5314,"summary":"  Done: api.rb, checked  ","branch":"kits-by-buildings"}`)
	if len(got) != 1 || got[0] != "5314|Отчёт|kits-by-buildings|agent|Done: api.rb, checked" {
		t.Fatalf("announced %q", got)
	}
	// A later result without a branch keeps the branch.
	callTool(t, h, "task_result", `{"task_id":5314,"summary":"After the review: ok"}`)
	r, ok, err := in.Store.Result(t.Context(), 5314)
	if err != nil || !ok || r.Text != "After the review: ok" || r.Branch != "kits-by-buildings" || r.By != "agent" {
		t.Fatalf("saved %+v %v %v", r, ok, err)
	}
	if err := in.Store.SaveResult(t.Context(), 5314, "my text", "", "user"); err != nil {
		t.Fatal(err)
	}
	if r, _, _ := in.Store.Result(t.Context(), 5314); r.By != "user" || r.Branch != "kits-by-buildings" {
		t.Fatalf("user edit %+v", r)
	}
}

// An agent has no way to write to a task chat on its own: it can only draft.
func TestNoToolWritesToATaskChatWithoutApproval(t *testing.T) {
	h, _ := newHandler2(t)
	r := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	list := w.Body.String()
	if !strings.Contains(list, `"task_result"`) {
		t.Fatalf("no tool list: %s", list)
	}
	for _, name := range []string{"task_note", "send_message"} {
		if strings.Contains(list, `"`+name+`"`) {
			t.Fatalf("%s is offered", name)
		}
	}
}

func newHandler2(t *testing.T) (http.Handler, *inbox.Inbox) { return newHandlerWith(t, false) }

// pngPixel is a 1×1 PNG.
var pngPixel, _ = base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==")

func TestTaskFilesAndFileGet(t *testing.T) {
	dir := t.TempDir()
	h, _ := newHandlerDeps(t, false, func(d *Deps) { d.FilesDir = dir })

	res := callTool(t, h, "task_get", `{"task_id": 5314}`)
	files, _ := res["files"].([]any)
	if len(files) != 2 || res["files_error"] != nil {
		t.Fatalf("files: %v (error %v)", res["files"], res["files_error"])
	}
	first, second := files[0].(map[string]any), files[1].(map[string]any)
	if first["id"] != 501.0 || first["from"] != "task" || first["name"] != "ТЗ.txt" || second["id"] != 502.0 || second["from"] != "chat" {
		t.Fatalf("files: %v", files)
	}

	// A text file: saved, and its text in the result.
	res = callTool(t, h, "file_get", `{"file_id": 501}`)
	if res["text"] != "сделать API" || res["name"] != "ТЗ.txt" || res["content_type"] != "text/plain" {
		t.Fatalf("file_get 501: %v", res)
	}
	data, err := os.ReadFile(filepath.Join(dir, "501", "ТЗ.txt"))
	if err != nil || string(data) != "сделать API" || res["path"] != filepath.Join(dir, "501", "ТЗ.txt") {
		t.Fatalf("saved file: %q %v %v", data, err, res["path"])
	}

	// A link off the portal is not followed; the portal's download page is.
	res = callTool(t, h, "file_get", `{"file_id": 502}`)
	if res["content_type"] != "image/png" || res["size"] != float64(len(pngPixel)) || res["text"] != nil {
		t.Fatalf("file_get 502: %v", res)
	}

	// chat_history lists a message's files.
	res = callTool(t, h, "chat_history", `{"dialog_id": "88", "limit": 1}`)
	msg := res["messages"].([]any)[0].(map[string]any)
	if fmt.Sprint(msg["files"]) != "[map[id:502 name:скрин.png size:68 type:image]]" {
		t.Fatalf("message files: %v", msg["files"])
	}
}
