package api

import (
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestStageAndDeadline(t *testing.T) {
	e := newEnv(t)
	code, out := e.do(t, "POST", "/task/300/stage", `{}`)
	if code != 200 || out["moved"] != true || out["stage"] != "В РАБОТЕ" || out["previous"] != "НОВОЕ" {
		t.Fatalf("stage: %d %v", code, out)
	}
	code, out = e.do(t, "GET", "/task/300/deadline?hours=12", "")
	if code != 200 || out["days"] != float64(2) || out["can_set"] != true || out["set"] != false {
		t.Fatalf("estimate: %d %v", code, out)
	}
	if len(e.port.writes) != 1 {
		t.Fatalf("an estimate must not write: %v", e.port.writes)
	}
	if err := e.in.Store.SaveEstimate(t.Context(), 300, 12, "api"); err != nil {
		t.Fatal(err)
	}
	code, out = e.do(t, "GET", "/task/300/estimate", "")
	est, _ := out["estimate"].(map[string]any)
	preview, _ := out["preview"].(map[string]any)
	if code != 200 || est["hours"] != float64(12) || est["note"] != "api" || preview["deadline"] == "" {
		t.Fatalf("proposal: %d %v", code, out)
	}
	code, out = e.do(t, "POST", "/task/300/deadline", `{"hours":12,"deadline":"2020-01-01T19:00:00+03:00"}`)
	if code != 200 || out["set"] != false || len(e.port.writes) != 1 {
		t.Fatalf("stale date: %d %v", code, out)
	}
	code, out = e.do(t, "POST", "/task/300/deadline", fmt.Sprintf(`{"hours":12,"deadline":%q}`, preview["deadline"]))
	if code != 200 || out["set"] != true {
		t.Fatalf("set: %d %v", code, out)
	}
	if code, out := e.do(t, "GET", "/task/300/estimate", ""); code != 200 || out["estimate"] != nil {
		t.Fatalf("a set deadline keeps no proposal: %d %v", code, out)
	}
	// A proposal for a task that has a deadline by now is dropped.
	if err := e.in.Store.SaveEstimate(t.Context(), 12, 4, ""); err != nil {
		t.Fatal(err)
	}
	if code, out := e.do(t, "GET", "/task/12/estimate", ""); code != 200 || out["estimate"] != nil {
		t.Fatalf("stale proposal shown: %d %v", code, out)
	}
	if _, ok, _ := e.in.Store.Estimate(t.Context(), 12); ok {
		t.Fatal("stale proposal kept")
	}
	// Task 12 has a deadline and is completed: nothing is written.
	code, out = e.do(t, "POST", "/task/12/deadline", `{"hours":12}`)
	if code != 200 || out["set"] != false {
		t.Fatalf("existing: %d %v", code, out)
	}
	w := e.port.writes
	if len(w) != 2 || w[0] != "task.stages.movetask 300 220" || !strings.HasPrefix(w[1], "tasks.task.update 300 20") || !strings.HasSuffix(w[1], "T19:00:00+03:00") {
		t.Fatalf("writes %q", w)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/task/300/deadline?hours=x", ""},
		{"GET", "/task/300/deadline?hours=NaN", ""},
		{"POST", "/task/300/deadline", `{"hours":0}`},
		{"POST", "/task/300/stage", `[]`},
	} {
		if code, _ := e.do(t, c.method, c.path, c.body); code != 400 {
			t.Errorf("%v: %d", c, code)
		}
	}
	if code, _ := e.do(t, "POST", "/task/404/deadline", `{"hours":1}`); code != 404 {
		t.Errorf("missing task: %d", code)
	}
}

func TestResultCanBeReadAndWrittenByTheUser(t *testing.T) {
	e := newEnv(t)
	if code, out := e.do(t, "GET", "/task/300/result", ""); code != 200 || out["result"] != nil {
		t.Fatalf("empty: %d %v", code, out)
	}
	code, out := e.do(t, "POST", "/task/300/result", `{"text":"  done in the branch  ","branch":"kits"}`)
	res, _ := out["result"].(map[string]any)
	if code != 200 || res["text"] != "done in the branch" || res["by"] != "user" || res["branch"] != "kits" {
		t.Fatalf("saved: %d %v", code, out)
	}
	if code, out := e.do(t, "GET", "/task/300/result", ""); code != 200 || out["result"] == nil {
		t.Fatalf("read back: %d %v", code, out)
	}
	for _, body := range []string{`{"text":""}`, `{"text":"   "}`, `{"text":"` + strings.Repeat("я", 6001) + `"}`, `[]`} {
		if code, _ := e.do(t, "POST", "/task/300/result", body); code != 400 {
			t.Errorf("%.20s: %d", body, code)
		}
	}
}

func TestBitrixResultBlock(t *testing.T) {
	e := newEnv(t)
	code, out := e.do(t, "GET", "/task/300/results", "")
	list, _ := out["results"].([]any)
	first, _ := list[0].(map[string]any)
	if code != 200 || len(list) != 1 || first["text"] != "GET /menu returns building_id\nPOST /add works too" || first["created_by"] != float64(54) || out["me"] != float64(54) {
		t.Fatalf("list: %d %v", code, out)
	}
	if code, out := e.do(t, "GET", "/task/301/results", ""); code != 200 || len(out["results"].([]any)) != 0 {
		t.Fatalf("empty list: %d %v", code, out)
	}

	// Nothing to write: no text and nothing saved.
	if code, _ := e.do(t, "POST", "/task/300/results", `{}`); code != 400 {
		t.Fatalf("no text: %d", code)
	}
	// The text goes in as a comment of the task, then the comment becomes the result.
	code, out = e.do(t, "POST", "/task/300/results", `{"text":"Первый абзац\n\nВторой: GET /menu"}`)
	if code != 200 || out["comment_id"] != float64(777) {
		t.Fatalf("post: %d %v", code, out)
	}
	w := e.port.writes
	if len(w) != 2 || w[0] != "comment 300 [p]|Первый абзац|[/p]|[p]|Второй: GET /menu|[/p]" || w[1] != "result-from-comment 777" {
		t.Fatalf("writes %q", w)
	}
	// The same text is not written twice; the saved text carries the mark.
	if code, _ := e.do(t, "POST", "/task/300/results", `{"text":"Первый абзац\n\nВторой: GET /menu"}`); code != 409 || len(e.port.writes) != 2 {
		t.Fatalf("twice: %d %q", code, e.port.writes)
	}
	if _, out := e.do(t, "GET", "/task/300/result", ""); out["result"].(map[string]any)["posted_at"] == "" {
		t.Fatalf("not marked: %v", out)
	}
	// With no text in the request the saved one is used; an edit clears the mark.
	if _, _ = e.do(t, "POST", "/task/300/result", `{"text":"Новый текст"}`); true {
		if _, out := e.do(t, "GET", "/task/300/result", ""); out["result"].(map[string]any)["posted_at"] != nil {
			t.Fatalf("mark stays after an edit: %v", out)
		}
	}
	if code, out := e.do(t, "POST", "/task/300/results", `{}`); code != 200 || out["comment_id"] != float64(777) {
		t.Fatalf("saved text: %d %v", code, out)
	}
	// A closed task refuses; so does a text that is too long.
	if code, _ := e.do(t, "POST", "/task/12/results", `{"text":"x"}`); code != 409 {
		t.Fatalf("closed: %d", code)
	}
	if code, _ := e.do(t, "POST", "/task/300/results", `{"text":"`+strings.Repeat("я", 6001)+`"}`); code != 400 {
		t.Fatalf("long: %d", code)
	}
}

// A comment that was posted but could not be marked is not posted again.
func TestHalfDoneResultIsRetriedWithoutAnotherComment(t *testing.T) {
	e := newEnv(t)
	code, out := e.do(t, "POST", "/task/302/results", `{"text":"for the frontend"}`)
	if code != 502 || !strings.Contains(fmt.Sprint(out["error"]), "ACCESS_DENIED") && !strings.Contains(fmt.Sprint(out), "was posted but not marked") {
		t.Fatalf("first try: %d %v", code, out)
	}
	if code, _ := e.do(t, "POST", "/task/302/results", `{"text":"for the frontend"}`); code != 502 {
		t.Fatalf("second try: %d", code)
	}
	var comments, marks int
	for _, w := range e.port.writes {
		if strings.HasPrefix(w, "comment 302") {
			comments++
		}
		if w == "result-from-comment 778" {
			marks++
		}
	}
	if comments != 1 || marks != 2 {
		t.Fatalf("%d comments, %d marks: %q", comments, marks, e.port.writes)
	}
	// Other text is a new write.
	e.do(t, "POST", "/task/302/results", `{"text":"other text"}`)
	n := 0
	for _, w := range e.port.writes {
		if strings.HasPrefix(w, "comment 302") {
			n++
		}
	}
	if n != 2 {
		t.Fatalf("a different text must be its own comment: %q", e.port.writes)
	}
}

func TestResultWritesDoNotOverlap(t *testing.T) {
	e := newEnv(t)
	var wg sync.WaitGroup
	codes := make([]int, 4)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i], _ = e.do(t, "POST", "/task/300/results", `{"text":"same text pressed four times"}`)
		}()
	}
	wg.Wait()
	ok, conflict := 0, 0
	for _, c := range codes {
		switch c {
		case 200:
			ok++
		case 409:
			conflict++
		}
	}
	comments := 0
	for _, w := range e.port.writes {
		if strings.HasPrefix(w, "comment 300") {
			comments++
		}
	}
	if ok != 1 || conflict != 3 || comments != 1 {
		t.Fatalf("codes %v, %d comments", codes, comments)
	}
}

func TestTaskHasChecklists(t *testing.T) {
	e := newEnv(t)
	code, out := e.do(t, "GET", "/task/300", "")
	got := fmt.Sprint(out["checklists"])
	if code != 200 || !strings.Contains(got, "Чек-лист 1") || !strings.Contains(got, "done:true") || !strings.Contains(got, "title:пункт") {
		t.Fatalf("%d %v", code, out)
	}
}
