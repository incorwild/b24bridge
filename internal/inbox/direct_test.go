package inbox

import (
	"context"
	"testing"
	"time"

	"b24bridge/internal/bitrix"
)

func TestDirectOnly(t *testing.T) {
	for _, only := range []bool{false, true} {
		in, fp := newTest(t)
		in.Filter.DirectOnly = only
		ctx := context.Background()
		msg := func(id int64, dialog, text string) {
			t.Helper()
			ev := bitrix.Event{Event: bitrix.EvMessage, Payload: bitrix.Payload{MessageID: id, DialogID: dialog, SenderID: 88, Text: text}}
			if err := in.Handle(ctx, ev); err != nil {
				t.Fatal(err)
			}
		}
		msg(1, "88", "привет")
		msg(2, "chat100", "[USER=54]Я[/USER] глянь")
		msg(3, "chat5986", "по задаче")

		now := time.Now().Format(time.RFC3339)
		hist := func(id int64) bitrix.History {
			return bitrix.History{Messages: []bitrix.HistoryMessage{{ID: id, AuthorID: 88, Text: "[USER=54]Я[/USER] ау", Date: now}}}
		}
		fp.hist = map[string]bitrix.History{"89": hist(11), "chat100": hist(12), "chat5986": hist(13)}
		fp.unread = []bitrix.RecentItem{{ID: "89", Counter: 1}, {ID: "chat100", Counter: 1}}
		if err := in.Backfill(ctx, time.Now().Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}

		items, err := in.Store.List(ctx, "new", 50)
		if err != nil {
			t.Fatal(err)
		}
		got := map[int64]bool{}
		for _, it := range items {
			got[it.MessageID] = true
		}
		want := 6
		if only {
			want = 2
		}
		if len(got) != want || !got[1] || !got[11] {
			t.Errorf("DirectOnly=%v: got %v, want %d messages incl. 1 and 11", only, got, want)
		}
	}
}
