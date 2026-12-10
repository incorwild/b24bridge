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

func TestAttachIDsAndChatFiles(t *testing.T) {
	for in, want := range map[string]string{`["n10",11,"12"]`: "[n10 11 12]", `false`: "[]", `null`: "[]", `""`: "[]"} {
		var a AttachIDs
		if err := json.Unmarshal([]byte(in), &a); err != nil || fmt.Sprint([]string(a)) != want {
			t.Errorf("%s: %v %v", in, a, err)
		}
	}
	for _, in := range []string{`[{"id":5,"name":"a"}]`, `{"5":{"id":"5","name":"a"}}`} {
		var l ChatFileList
		if err := json.Unmarshal([]byte(in), &l); err != nil || len(l) != 1 || l[0].ID.Int() != 5 || l[0].Name != "a" {
			t.Errorf("%s: %+v %v", in, l, err)
		}
	}
	if got := fmt.Sprint(FileIDs([]byte(`{"FILE_ID":["7",8]}`))); got != "[7 8]" {
		t.Errorf("FileIDs: %s", got)
	}
	if FileIDs([]byte(`[]`)) != nil {
		t.Error("empty params have no files")
	}
}

// A login page in place of the file is a lost session, not a file.
func TestOpenFileLoginRedirect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/disk.file.get.json":
			fmt.Fprintf(w, `{"result":{"ID":"5","NAME":"a.pdf","DOWNLOAD_URL":"http://%s/dl"}}`, r.Host)
		default:
			http.Redirect(w, r, "/auth/?backurl=x", http.StatusFound)
		}
	}))
	defer srv.Close()
	c, _ := New(Options{Portal: srv.URL, Cookie: "PHPSESSID=x", MinInterval: -1})
	_, err := c.OpenFile(context.Background(), 5)
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("got %v", err)
	}
}
