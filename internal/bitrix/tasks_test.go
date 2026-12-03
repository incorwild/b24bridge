package bitrix

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Shapes from tasks.task.list on a cloud portal: a task without a group has
// "group": [] (an empty PHP array), one with a group has an object.
func TestTaskJSONFromPortal(t *testing.T) {
	var out struct {
		Tasks []Task `json:"tasks"`
	}
	raw := `{"tasks":[
		{"id":"1","title":"a","status":"2","responsibleId":"54","accomplices":[],"group":[],"creator":{"id":"20","name":"Анна","link":"/u/20/","icon":"/i.png"},"responsible":[]},
		{"id":"2","title":"b","status":"3","responsibleId":"54","accomplices":["7"],"group":{"id":"30","name":"Сайт","opened":true},"creator":null}
	]}`
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	a, b := out.Tasks[0], out.Tasks[1]
	if a.Group == nil || a.Group.Name != "" || a.Creator.Name != "Анна" || a.Responsible.Name != "" {
		t.Fatalf("task 1: %+v %+v %+v", a.Group, a.Creator, a.Responsible)
	}
	if b.Group.Name != "Сайт" || b.Group.ID.Int() != 30 || b.Creator != nil {
		t.Fatalf("task 2: %+v %+v", b.Group, b.Creator)
	}
	if err := json.Unmarshal([]byte(`{"tasks":[{"id":"3","group":{"id":5,"name":7}}]}`), &out); err == nil {
		t.Fatal("a malformed object must still fail")
	}
}

func TestMyRole(t *testing.T) {
	task := Task{ResponsibleID: "5", Accomplices: []ID{"6"}, CreatedBy: "7", Auditors: []ID{"8"}}
	for id, want := range map[int64]string{5: "responsible", 6: "accomplice", 7: "creator", 8: "auditor", 9: ""} {
		if got := task.MyRole(id); got != want {
			t.Errorf("user %d: %q, want %q", id, got, want)
		}
	}
	if task.Role(7) != "" {
		t.Error("Role must keep meaning 'works on it'")
	}
}

func TestListTasksUnknownRole(t *testing.T) {
	_, err := (&Client{}).ListTasks(context.Background(), TaskFilter{Roles: []string{"boss"}})
	if !errors.Is(err, ErrUnknownRole) {
		t.Fatalf("got %v", err)
	}
}

func TestTaskCallNotFound(t *testing.T) {
	for _, body := range []string{`{"result":{"task":[]}}`, `{"result":[]}`, `{"result":{"task":null}}`} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, body)
		}))
		c, err := New(Options{Portal: srv.URL, Cookie: "PHPSESSID=x; BITRIX_SM_UIDH=h", MinInterval: -1})
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.TaskDetail(context.Background(), 1)
		if !errors.Is(err, ErrTaskNotFound) {
			t.Fatalf("%s: got %v", body, err)
		}
		srv.Close()
	}
}

func TestPlainBBAndParagraphs(t *testing.T) {
	if got := PlainBB("[p]\nGET /a\n[/p]\n[p]\n[B]x[/B] [url]https://e.x[/url]\n[/p]"); got != "GET /a\nx https://e.x" {
		t.Fatalf("%q", got)
	}
	if got := paragraphs("one\ntwo\n\n\n three \r\n\r\nfour"); got != "[p]\none\ntwo\n[/p]\n[p]\nthree\n[/p]\n[p]\nfour\n[/p]" {
		t.Fatalf("%q", got)
	}
	for in, want := range map[string]int64{`777`: 777, `"778"`: 778, `{"commentId":"779"}`: 779, `{"id":780}`: 780, `[]`: 0, `null`: 0} {
		if got := commentIDOf([]byte(in)); got != want {
			t.Errorf("%s: %d, want %d", in, got, want)
		}
	}
}
