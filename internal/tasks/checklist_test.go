package tasks

import (
	"encoding/json"
	"reflect"
	"testing"

	"b24bridge/internal/bitrix"
)

func TestChecklistTree(t *testing.T) {
	// The portal mixes numbers and strings in the same field.
	var rows []bitrix.ChecklistItem
	err := json.Unmarshal([]byte(`[
		{"ID":"3","PARENT_ID":"1","TITLE":"second","SORT_INDEX":"1","IS_COMPLETE":"N","IS_IMPORTANT":"Y"},
		{"ID":"1","PARENT_ID":0,"TITLE":"List","SORT_INDEX":"0","IS_COMPLETE":"N"},
		{"ID":"2","PARENT_ID":"1","TITLE":"first","SORT_INDEX":"0","IS_COMPLETE":"Y"},
		{"ID":"4","PARENT_ID":"3","TITLE":"nested","SORT_INDEX":"0","IS_COMPLETE":"N"},
		{"ID":"5","PARENT_ID":"99","TITLE":"orphan","SORT_INDEX":"9","IS_COMPLETE":"N"}
	]`), &rows)
	if err != nil {
		t.Fatal(err)
	}
	want := []CheckItem{
		{Title: "List", Items: []CheckItem{
			{Title: "first", Done: true},
			{Title: "second", Important: true, Items: []CheckItem{{Title: "nested"}}},
		}},
		{Title: "orphan"},
	}
	if got := ChecklistTree(rows); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v", got)
	}
}
