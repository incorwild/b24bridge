package main

import (
	"testing"

	"b24bridge/internal/bitrix"
)

func TestWebhookEventsDefaults(t *testing.T) {
	if got := eventNames(webhookEvents("", "")); got != "inbox.batch,session.logged_out,session.restored" {
		t.Fatalf("default: %s", got)
	}
	if got := eventNames(webhookEvents("", "0")); got != "inbox.new,session.logged_out,session.restored" {
		t.Fatalf("no batching: %s", got)
	}
	if got := eventNames(webhookEvents("*", "")); got != "*" {
		t.Fatalf("all: %s", got)
	}
	if got := eventNames(webhookEvents("message, message.ack", "")); got != "message,message.ack" {
		t.Fatalf("list: %s", got)
	}
}

func TestForwardEvent(t *testing.T) {
	for _, c := range []struct {
		dialog                         string
		system, directOnly, skipSystem bool
		want                           bool
	}{
		{"88", false, true, true, true},
		{"chat100", false, true, true, false},
		{"", false, true, true, false}, // unknown dialog
		{"chat100", false, false, true, true},
		{"chat100", true, false, true, false},
		{"chat100", true, false, false, true},
	} {
		ev := bitrix.Event{Payload: bitrix.Payload{DialogID: c.dialog, System: c.system}}
		if got := forwardEvent(ev, c.directOnly, c.skipSystem); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
}
