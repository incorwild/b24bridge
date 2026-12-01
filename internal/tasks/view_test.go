package tasks

import (
	"encoding/json"
	"strings"
	"testing"

	"b24bridge/internal/bitrix"
)

func TestViewOfSnakeCaseWithNames(t *testing.T) {
	var bt bitrix.Task
	raw := `{"id":"7","title":"T","status":"3","description":"[B]bold[/B] text","priority":"2",
		"responsibleId":"20","accomplices":["54"],"auditors":["9"],"createdBy":"54","chatId":"77",
		"groupId":"30","activityDate":"2026-11-30T10:00:00+03:00","deadline":"2026-12-01T18:00:00+03:00",
		"responsible":{"id":"20","name":"Анна"},"creator":{"id":"54","name":"Я"},"group":{"id":"30","name":"Сайт"}}`
	if err := json.Unmarshal([]byte(raw), &bt); err != nil {
		t.Fatal(err)
	}
	v := ViewOf(bt, 54, "https://p/task/7/")
	if v.ID != 7 || v.Status != "in_progress" || v.Description != "bold text" || v.Priority != 2 ||
		v.ResponsibleID != 20 || v.Responsible != "Анна" || v.CreatorID != 54 || v.Creator != "Я" ||
		v.ChatID != 77 || v.GroupID != 30 || v.Group != "Сайт" || v.MyRole != "accomplice" || v.URL != "https://p/task/7/" {
		t.Fatalf("%+v", v)
	}
	b, _ := json.Marshal(v)
	for _, k := range []string{`"responsible_id":20`, `"chat_id":77`, `"activity_date":"2026-11-30T10:00:00+03:00"`, `"my_role":"accomplice"`, `"accomplices":[54]`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("missing %s in %s", k, b)
		}
	}
	for _, k := range []string{"responsibleId", "chatId", "activityDate", "createdBy", "description_text", "status_name"} {
		if strings.Contains(string(b), `"`+k+`"`) {
			t.Errorf("camelCase key %s in %s", k, b)
		}
	}
}
