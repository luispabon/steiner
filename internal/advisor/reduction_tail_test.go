package advisor

import (
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/provider"
)

func TestSplitInFlightTurnKeepsAssistantAndSiblingResultsVerbatim(t *testing.T) {
	transcript := []provider.Message{{Role: provider.MessageRoleUser, Content: "history"}}
	tail := []provider.Message{
		{Role: provider.MessageRoleAssistant, Content: "call", ToolCalls: []provider.ToolCall{{ID: "advisor", Name: ToolName}, {ID: "sibling", Name: "bash"}}},
		{Role: provider.MessageRoleTool, Name: "bash", ToolCallID: "sibling", Content: "sibling result"},
	}
	transcript = append(transcript, tail...)
	base, gotTail := splitInFlightTurn(transcript)
	if len(base) != 1 || !reflect.DeepEqual(gotTail, tail) {
		t.Fatalf("splitInFlightTurn() = %#v, %#v; want prefix and verbatim tail %#v", base, gotTail, tail)
	}
	for _, message := range gotTail {
		if message.Content == "" {
			continue
		}
		if strings.Contains(message.Content, "omitted") {
			t.Fatalf("in-flight tail was reduced: %#v", gotTail)
		}
	}
}
