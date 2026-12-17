package output

import (
	"bytes"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/toolpreview"
)

// TestPlainRendererSanitizesToolOutput checks that raw controls in tool
// results never reach the terminal, for both live and replayed tool results.
func TestPlainRendererSanitizesToolOutput(t *testing.T) {
	t.Parallel()

	const raw = "\x1b]0;pwned\x07\x1b[2Jvisible\r"

	tests := []struct {
		name   string
		events []evt.Event
	}{
		{
			name:   "live tool call",
			events: []evt.Event{evt.NewToolCallStartedEvent(1, "bash", "call-1", map[string]any{"command": "echo " + raw}), evt.NewToolCallFinishedEvent(1, "bash", "call-1", raw, nil)},
		},
		{
			name:   "replayed tool result",
			events: []evt.Event{evt.NewToolCallFinishedEventWithAdmission(0, "bash", "call-1", raw, nil, toolpreview.Preview{}, nil)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			renderer := NewPlainRenderer(&buf, WithTheme(Theme{}))
			for _, event := range tt.events {
				renderer.OnEvent(event)
			}

			out := buf.String()
			requireNoControls(t, "plain output", out)
			if !strings.Contains(out, "visible") {
				t.Errorf("plain output = %q, want visible text kept", out)
			}
		})
	}
}

// TestPlainRendererLeavesToolResultEventUnchanged checks that sanitizing for
// display does not change the stored event payload.
func TestPlainRendererLeavesToolResultEventUnchanged(t *testing.T) {
	t.Parallel()

	const raw = "\x1b[31mred\x1b[0m\r\nnext"
	event := evt.NewToolCallFinishedEvent(1, "bash", "call-1", raw, nil)

	var buf bytes.Buffer
	renderer := NewPlainRenderer(&buf, WithTheme(Theme{}))
	renderer.OnEvent(event)

	payload, ok := event.Payload.(evt.ToolCallFinishedEvent)
	if !ok {
		t.Fatalf("payload type = %T, want ToolCallFinishedEvent", event.Payload)
	}
	if payload.Result != raw {
		t.Errorf("Result = %q, want unchanged %q", payload.Result, raw)
	}
}
