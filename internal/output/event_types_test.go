package output

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/evt"
)

func TestProviderDiagnosticEventIncludesTimingFields(t *testing.T) {
	data, err := json.Marshal(evt.NewProviderDiagnosticEvent(evt.ProviderDiagnosticEvent{
		TTFTMillis:     12,
		DurationMillis: 34,
	}))
	if err != nil {
		t.Fatalf("marshal provider diagnostic event: %v", err)
	}
	for _, want := range []string{`"ttft_millis":12`, `"duration_millis":34`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("event JSON = %s, missing %s", data, want)
		}
	}
}

func TestProviderDiagnosticEventMarshalsRetryReset(t *testing.T) {
	data, err := json.Marshal(evt.NewProviderDiagnosticEvent(evt.ProviderDiagnosticEvent{
		Kind:       evt.DiagnosticKindRetry,
		RetryReset: true,
	}))
	if err != nil {
		t.Fatalf("marshal provider diagnostic event: %v", err)
	}
	if !strings.Contains(string(data), `"retry_reset":true`) {
		t.Errorf("event JSON = %s, missing retry_reset", data)
	}

	plain, err := json.Marshal(evt.NewProviderDiagnosticEvent(evt.ProviderDiagnosticEvent{Kind: evt.DiagnosticKindRetry}))
	if err != nil {
		t.Fatalf("marshal provider diagnostic event: %v", err)
	}
	if strings.Contains(string(plain), "retry_reset") {
		t.Errorf("event JSON = %s, want retry_reset omitted when false", plain)
	}
}

func TestSkillEventJSONFieldNames(t *testing.T) {
	truncated, err := json.Marshal(evt.NewSkillTruncatedEvent("docs", 2048, 1024))
	if err != nil {
		t.Fatalf("marshal skill_truncated event: %v", err)
	}
	truncatedText := string(truncated)
	for _, want := range []string{`"type":"skill_truncated"`, `"name":"docs"`, `"size_bytes":2048`, `"cap_bytes":1024`} {
		if !strings.Contains(truncatedText, want) {
			t.Errorf("skill_truncated JSON = %s, missing %s", truncated, want)
		}
	}

	state, err := json.Marshal(evt.NewSkillStateEvent("docs", evt.SkillStateDisabled))
	if err != nil {
		t.Fatalf("marshal skill_state event: %v", err)
	}
	stateText := string(state)
	for _, want := range []string{`"type":"skill_state"`, `"name":"docs"`, `"state":"disabled"`} {
		if !strings.Contains(stateText, want) {
			t.Errorf("skill_state JSON = %s, missing %s", state, want)
		}
	}
}

func TestDelegationWorktreeDisposalEventJSON(t *testing.T) {
	event := evt.WithAgentTypeScope(evt.WithAgentScope(evt.NewDelegationWorktreeDisposalEvent("child-1", false, "failed"), "child-1"), "code")
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	jsonText := string(data)
	for _, want := range []string{`"type":"delegation_worktree_disposal"`, `"agent_id":"child-1"`, `"removed":false`, `"error":"failed"`, `"agent_type":"code"`} {
		if !strings.Contains(jsonText, want) {
			t.Errorf("event JSON = %s, missing %s", jsonText, want)
		}
	}
}

func TestDelegationStartedEventIncludesAgentType(t *testing.T) {
	event := evt.NewDelegationStartedEvent(evt.DelegationOccurrence{CallID: "call-1", AgentID: "child-1"}, "inspect", "model-a", "code")
	payload, ok := event.Payload.(evt.DelegationStartedEvent)
	if !ok {
		t.Fatalf("payload type = %T, want DelegationStartedEvent", event.Payload)
	}
	if payload.AgentType != "code" {
		t.Errorf("AgentType = %q, want %q", payload.AgentType, "code")
	}
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	if !strings.Contains(string(data), `"agent_type":"code"`) {
		t.Errorf("event JSON = %s, want agent_type", data)
	}
}

func TestBashArtifactTruncatedEventJSONAndRender(t *testing.T) {
	const message = "warning: bash artifact truncated: partial output saved to .steiner/artifacts/call-1.txt"
	event := evt.NewBashArtifactTruncatedEvent(3, "call-1", ".steiner/artifacts/call-1.txt", message)
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	for _, want := range []string{`"type":"bash_artifact_truncated"`, `"turn":3`, `"call_id":"call-1"`, `"file_path":".steiner/artifacts/call-1.txt"`, `"message":"warning: bash artifact truncated: partial output saved to .steiner/artifacts/call-1.txt"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("event JSON = %s, missing %s", data, want)
		}
	}

	seg := renderEvent(event)
	if seg.Channel != ChannelStatus || seg.Label != "bash artifact" || seg.Text != message {
		t.Errorf("segment = %+v, want status channel, bash artifact label and message", seg)
	}
}

func TestDelegationLifecycleEventsFlattenOccurrenceJSON(t *testing.T) {
	occ := evt.DelegationOccurrence{CallID: "call-1", BatchID: "batch-1", AgentID: "agent-1"}
	tests := []struct {
		name  string
		event evt.Event
	}{
		{"accepted", evt.NewDelegationAcceptedEvent(occ, "g")},
		{"queued", evt.NewDelegationQueuedEvent(occ, "code", "task")},
		{"started", evt.NewDelegationStartedEvent(occ, "task", "alias", "code")},
		{"cache waiting", evt.NewDelegationCacheWaitingEvent(occ, time.Unix(1, 0))},
		{"cache released", evt.NewDelegationCacheReleasedEvent(occ, evt.DelegationCacheReleaseTimeout, 2500)},
		{"complete", evt.NewDelegationCompleteEvent(evt.DelegationCompleteParams{DelegationOccurrence: occ, Status: "complete"})},
		{"failed", evt.NewDelegationFailedEvent(evt.DelegationFailedParams{DelegationOccurrence: occ, Error: "boom"})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.event)
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Payload map[string]any `json:"payload"`
			}
			if err := json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{"call_id": "call-1", "batch_id": "batch-1", "agent_id": "agent-1"} {
				if got, _ := decoded.Payload[key].(string); got != want {
					t.Errorf("payload[%q] = %v, want %q (JSON must stay flat: %s)", key, decoded.Payload[key], want, data)
				}
			}
			if _, nested := decoded.Payload["DelegationOccurrence"]; nested {
				t.Errorf("occurrence must be flattened, got %s", data)
			}
		})
	}
}

func TestDelegationCacheReleasedEventJSON(t *testing.T) {
	testCases := []struct {
		name     string
		reason   evt.DelegationCacheReleaseReason
		waitedMs int64
	}{
		{name: "leader first response", reason: evt.DelegationCacheReleaseLeaderFirstResponse, waitedMs: 2100},
		{name: "leader exited", reason: evt.DelegationCacheReleaseLeaderExited, waitedMs: 1800},
		{name: "timeout", reason: evt.DelegationCacheReleaseTimeout, waitedMs: 10000},
		{name: "cancelled", reason: evt.DelegationCacheReleaseCancelled, waitedMs: 0},
	}
	occ := evt.DelegationOccurrence{CallID: "call-1", AgentID: "child-1"}
	for _, tt := range testCases {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(evt.NewDelegationCacheReleasedEvent(occ, tt.reason, tt.waitedMs))
			if err != nil {
				t.Fatalf("marshal event: %v", err)
			}
			for _, want := range []string{
				`"type":"delegation_cache_released"`,
				fmt.Sprintf(`"waited_ms":%d`, tt.waitedMs),
				fmt.Sprintf(`"reason":%q`, string(tt.reason)),
				`"call_id":"call-1"`,
				`"agent_id":"child-1"`,
			} {
				if !strings.Contains(string(data), want) {
					t.Errorf("event JSON = %s, missing %s", data, want)
				}
			}
		})
	}
}

func TestDeliveredSubAgentKeepsParentCallIDKeyAndAddsBatchID(t *testing.T) {
	data, err := json.Marshal(evt.NewSubAgentsDeliveredEvent([]evt.DeliveredSubAgent{{AgentID: "a", Status: "complete", ParentCallID: "c", BatchID: "b"}}))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"parent_call_id":"c"`, `"batch_id":"b"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("event JSON = %s, missing %s", data, want)
		}
	}
}

func TestDelegationOccurrenceOmitsEmptyCallAndBatch(t *testing.T) {
	data, err := json.Marshal(evt.NewDelegationStartedEvent(evt.DelegationOccurrence{AgentID: "a"}, "task", "", ""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "call_id") || strings.Contains(string(data), "batch_id") || !strings.Contains(string(data), `"agent_id":"a"`) {
		t.Errorf("event JSON = %s, want agent_id only", data)
	}
}

func TestConsumptionEventsCarrySubmissionIDs(t *testing.T) {
	t.Run("user input omits an empty submission id", func(t *testing.T) {
		data, err := json.Marshal(evt.NewUserInputEvent("hello", "exec", nil))
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		if strings.Contains(string(data), "submission") {
			t.Errorf("event JSON = %s, want no submission key", data)
		}
	})
	t.Run("user input includes the submission id", func(t *testing.T) {
		data, err := json.Marshal(evt.NewUserInputEventWithSubmission("hello", "", nil, "sub-1"))
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		if !strings.Contains(string(data), `"submission_id":"sub-1"`) {
			t.Errorf("event JSON = %s, missing submission_id", data)
		}
	})
	t.Run("steer received omits empty submission ids", func(t *testing.T) {
		data, err := json.Marshal(evt.NewSteerReceivedEvent("steer", nil))
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		if strings.Contains(string(data), "submission") {
			t.Errorf("event JSON = %s, want no submission key", data)
		}
	})
	t.Run("steer received includes submission ids in order", func(t *testing.T) {
		data, err := json.Marshal(evt.NewSteerReceivedEventWithSubmissions("", nil, []string{"sub-1", "sub-2"}))
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		if !strings.Contains(string(data), `"submission_ids":["sub-1","sub-2"]`) {
			t.Errorf("event JSON = %s, want ordered submission ids", data)
		}
	})
}

func TestSteerReceivedEventIncludesImages(t *testing.T) {
	event := evt.NewSteerReceivedEvent("see [Image 1]", []evt.ImageBlock{{
		ID:        "img-1",
		FilePath:  "/tmp/shot.png",
		MediaType: "image/png",
		Width:     10,
		Height:    20,
		SizeBytes: 128,
	}})
	payload, ok := event.Payload.(evt.SteerReceivedEvent)
	if !ok {
		t.Fatalf("payload type = %T, want SteerReceivedEvent", event.Payload)
	}
	if payload.Text != "see [Image 1]" {
		t.Errorf("Text = %q, want %q", payload.Text, "see [Image 1]")
	}
	if len(payload.Images) != 1 {
		t.Fatalf("len(Images) = %d, want 1", len(payload.Images))
	}
	if payload.Images[0].FilePath != "/tmp/shot.png" {
		t.Errorf("Images[0].FilePath = %q, want %q", payload.Images[0].FilePath, "/tmp/shot.png")
	}
	data, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal event: %v", err)
	}
	for _, want := range []string{`"type":"steer_received"`, `"text":"see [Image 1]"`, `"file_path":"/tmp/shot.png"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("event JSON = %s, missing %s", data, want)
		}
	}
}
