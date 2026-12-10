package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"b24bridge/internal/inbox"
	"b24bridge/internal/orcabot"
)

type fakeBot struct {
	got []orcabot.Message
	err error
}

func (f *fakeBot) Deliver(_ context.Context, m orcabot.Message) error {
	if f.err != nil {
		return f.err
	}
	f.got = append(f.got, m)
	return nil
}

func TestNoBotNoHandoff(t *testing.T) {
	st, err := inbox.Open(t.TempDir() + "/inbox.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	s := &Server{Inbox: &inbox.Inbox{Store: st}}
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/task/1/bot", strings.NewReader("{}"))
	r.SetPathValue("id", "1")
	s.taskToBot(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// The panel learns the bot's name and which tasks it already has.
func TestBotInfoListsLinks(t *testing.T) {
	st, err := inbox.Open(t.TempDir() + "/inbox.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.SaveBotLink(t.Context(), 12508, "Иншкола", "panel"); err != nil {
		t.Fatal(err)
	}
	s := &Server{Inbox: &inbox.Inbox{Store: st}, Bot: &fakeBot{err: errors.New("x")}, BotName: "Иншкола"}
	w := httptest.NewRecorder()
	s.botInfo(w, httptest.NewRequest("GET", "/bot", nil))
	for _, want := range []string{`"name":"Иншкола"`, `"12508":{`, `"by":"panel"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s lacks %s", w.Body, want)
		}
	}
}
