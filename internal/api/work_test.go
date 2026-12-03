package api

import (
	"fmt"
	"strings"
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
