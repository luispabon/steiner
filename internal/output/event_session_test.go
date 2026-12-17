package output

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/luispabon/steiner/internal/evt"
)

func TestConversationResetEventSnapshot(t *testing.T) {
	skills := []string{"review"}
	event := evt.NewConversationResetEvent("plan", skills)
	skills[0] = "changed"
	payload := event.Payload.(evt.ConversationResetEvent)
	if payload.Mode != "plan" || !reflect.DeepEqual(payload.Skills, []string{"review"}) {
		t.Fatalf("payload = %#v, want plan with copied review skill", payload)
	}
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(data), `{"type":"conversation_reset","timestamp":"`+event.Timestamp.Format("2006-01-02T15:04:05.999999999Z07:00")+`","payload":{"mode":"plan","skills":["review"]}}`; got != want {
		t.Fatalf("JSON = %s, want payload with mode and skills: %s", got, want)
	}
	empty, err := json.Marshal(evt.NewConversationResetEvent("build", nil))
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Payload evt.ConversationResetEvent `json:"payload"`
	}
	if err := json.Unmarshal(empty, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Payload.Skills == nil || len(decoded.Payload.Skills) != 0 {
		t.Fatalf("empty skills = %#v, want non-nil empty slice", decoded.Payload.Skills)
	}
}
