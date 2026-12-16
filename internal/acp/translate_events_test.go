package acp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
)

func assertSessionUpdates(t *testing.T, got, want []sdk.SessionUpdate) {
	t.Helper()
	if reflect.DeepEqual(got, want) {
		return
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	t.Fatalf("updates = %s, want %s", gotJSON, wantJSON)
}

func compactionDiagnostic(severity, summaryPreview, summaryText string) output.Event {
	return output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
		Kind:           "compaction",
		Severity:       severity,
		SummaryPreview: summaryPreview,
		SummaryText:    summaryText,
	})
}

func TestEventTranslationChunks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		event output.Event
		want  []sdk.SessionUpdate
	}{
		{
			name:  "assistant chunk",
			event: output.NewAssistantChunkEventWithSource(1, "hello", output.ChunkSourceAssistant),
			want:  []sdk.SessionUpdate{sdk.UpdateAgentMessageText("hello")},
		},
		{
			name:  "thinking chunk",
			event: output.NewThinkingChunkEventWithSource(1, "reasoning", output.ChunkSourceAssistant),
			want:  []sdk.SessionUpdate{sdk.UpdateAgentThoughtText("reasoning")},
		},
		{
			name:  "empty assistant chunk",
			event: output.NewAssistantChunkEventWithSource(1, "", output.ChunkSourceAssistant),
		},
		{
			name:  "empty thinking chunk",
			event: output.NewThinkingChunkEventWithSource(1, "", output.ChunkSourceAssistant),
		},
		{
			name:  "wrong payload type",
			event: output.Event{Type: output.EventTypeAssistantChunk, Payload: output.ThinkingChunkEvent{Content: "x"}},
		},
		{
			name: "scoped child chunk",
			event: output.WithAgentScope(
				output.NewAssistantChunkEventWithSource(1, "child", output.ChunkSourceAssistant), "child-1"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var tr eventTranslation
			assertSessionUpdates(t, tr.translate(tt.event, clientCapabilities{}), tt.want)
		})
	}
}

func TestEventTranslationReplayAndLiveInput(t *testing.T) {
	t.Parallel()
	caps := clientCapabilities{}

	var live eventTranslation
	assertSessionUpdates(t,
		live.translate(output.NewUserInputEvent("client prompt", "acp", nil), caps), nil)
	assertSessionUpdates(t,
		live.translate(output.NewUserInputEvent("interactive prompt", "interactive", nil), caps), nil)
	assertSessionUpdates(t,
		live.translate(output.NewAssistantMessageEvent(1, "assistant", "streamed earlier"), caps), nil)
	assertSessionUpdates(t,
		live.translate(output.NewUserInputEvent("standalone resume", "resume", nil), caps),
		[]sdk.SessionUpdate{sdk.UpdateUserMessageText("standalone resume")})

	var replay eventTranslation
	assertSessionUpdates(t, replay.translate(output.NewReplayStartedEvent(), caps), nil)
	assertSessionUpdates(t,
		replay.translate(output.NewUserInputEvent("replayed prompt", "", []output.ImageBlock{
			{MediaType: "image/png", Data: "aW1hZ2U="},
			{MediaType: "image/png"},
		}), caps),
		[]sdk.SessionUpdate{
			sdk.UpdateUserMessageText("replayed prompt"),
			sdk.UpdateUserMessage(sdk.ImageBlock("aW1hZ2U=", "image/png")),
		})
	assertSessionUpdates(t,
		replay.translate(output.NewAssistantMessageEvent(0, "assistant", "replayed reply"), caps),
		[]sdk.SessionUpdate{sdk.UpdateAgentMessageText("replayed reply")})
	assertSessionUpdates(t,
		replay.translate(output.NewAssistantMessageEvent(0, "assistant", ""), caps), nil)
	assertSessionUpdates(t, replay.translate(output.NewReplayFinishedEvent(), caps), nil)
	assertSessionUpdates(t,
		replay.translate(output.NewUserInputEvent("live prompt", "", nil), caps), nil)
	assertSessionUpdates(t,
		replay.translate(output.NewAssistantMessageEvent(0, "assistant", "live reply"), caps), nil)
}

func TestEventTranslationUsage(t *testing.T) {
	t.Parallel()
	caps := clientCapabilities{}
	usage := func(used, size uint64) []sdk.SessionUpdate {
		return []sdk.SessionUpdate{{
			UsageUpdate: &sdk.SessionUsageUpdate{SessionUpdate: "usage_update", Used: used, Size: size},
		}}
	}

	tests := []struct {
		name     string
		prepare  []output.Event
		finished output.ModelCallFinishedParams
		want     []sdk.SessionUpdate
	}{
		{
			name:     "no budget",
			finished: output.ModelCallFinishedParams{PromptTokens: 999},
		},
		{
			name: "byte budget ignored",
			prepare: []output.Event{
				output.NewContextBudgetEvent("project", 1, 10, 20, false),
			},
			finished: output.ModelCallFinishedParams{PromptTokens: 999},
		},
		{
			name: "window alias does not become used tokens",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
					Kind: "budget", ContextTokens: 1000, PromptTokens: 120, ContextWindow: 1000,
				}),
			},
			finished: output.ModelCallFinishedParams{PromptTokens: 120},
			want:     usage(120, 1000),
		},
		{
			name: "provider prompt tokens preferred",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
					Kind: "budget", ContextTokens: 1000, PromptTokens: 120, ContextWindow: 1000,
				}),
			},
			finished: output.ModelCallFinishedParams{PromptTokens: 250},
			want:     usage(250, 1000),
		},
		{
			name: "budget prompt tokens fallback",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
					Kind: "budget", PromptTokens: 400, ContextWindow: 1000,
				}),
			},
			want: usage(400, 1000),
		},
		{
			name: "zero used without positive prompt tokens",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
					Kind: "budget", ContextTokens: 733, PromptTokens: -5, ContextWindow: 1000,
				}),
			},
			finished: output.ModelCallFinishedParams{PromptTokens: -1},
			want:     usage(0, 1000),
		},
		{
			name: "missing window",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
					Kind: "budget", ContextTokens: 300, PromptTokens: 400,
				}),
			},
			finished: output.ModelCallFinishedParams{PromptTokens: 999},
		},
		{
			name: "zero budget ignored",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{Kind: "budget"}),
			},
			finished: output.ModelCallFinishedParams{PromptTokens: 999},
		},
		{
			name: "session loaded uses prompt tokens and window",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
					Kind: "session_loaded", ContextTokens: 8192, PromptTokens: 200, ContextWindow: 8192,
				}),
			},
			want: usage(200, 8192),
		},
		{
			name: "session loaded window alias only ignored",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
					Kind: "session_loaded", ContextTokens: 8192,
				}),
			},
			finished: output.ModelCallFinishedParams{PromptTokens: 999},
		},
		{
			name: "later byte budget keeps latest token budget",
			prepare: []output.Event{
				output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
					Kind: "budget", PromptTokens: 400, ContextWindow: 1000,
				}),
				output.NewContextBudgetEvent("project", 2, 10, 20, false),
			},
			want: usage(400, 1000),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var tr eventTranslation
			for _, ev := range tt.prepare {
				assertSessionUpdates(t, tr.translate(ev, caps), nil)
			}
			finished := output.NewModelCallFinishedEvent(tt.finished)
			assertSessionUpdates(t, tr.translate(finished, caps), tt.want)
		})
	}

	t.Run("model call cadence", func(t *testing.T) {
		var tr eventTranslation
		budget := output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind: "budget", PromptTokens: 120, ContextWindow: 1000,
		})
		assertSessionUpdates(t, tr.translate(budget, caps), nil)
		want := usage(120, 1000)
		assertSessionUpdates(t, tr.translate(output.NewModelCallFinishedEvent(output.ModelCallFinishedParams{}), caps), want)
		assertSessionUpdates(t, tr.translate(output.NewModelCallFinishedEvent(output.ModelCallFinishedParams{}), caps), want)
	})
}

func TestEventTranslationCompactionStandard(t *testing.T) {
	t.Parallel()
	caps := clientCapabilities{compaction: true}

	t.Run("lifecycle ids and summary chunks", func(t *testing.T) {
		var tr eventTranslation
		start := compactionDiagnostic("compacting", "", "")
		assertSessionUpdates(t, tr.translate(start, caps), []sdk.SessionUpdate{{
			CompactionUpdate: &sdk.SessionCompactionUpdate{
				CompactionId: "compaction-1", Status: sdk.CompactionStatusInProgress, SessionUpdate: "compaction_update",
			},
		}})
		assertSessionUpdates(t, tr.translate(start, caps), nil)

		done := compactionDiagnostic("info", "preview", "full summary")
		assertSessionUpdates(t, tr.translate(done, caps), []sdk.SessionUpdate{
			{CompactionSummaryChunk: &sdk.SessionUpdateCompactionSummaryChunk{
				CompactionId: "compaction-1", Content: sdk.TextBlock("full summary"), SessionUpdate: "compaction_summary_chunk",
			}},
			{CompactionUpdate: &sdk.SessionCompactionUpdate{
				CompactionId: "compaction-1", Status: sdk.CompactionStatusCompleted, SessionUpdate: "compaction_update",
			}},
		})

		assertSessionUpdates(t, tr.translate(start, caps), []sdk.SessionUpdate{{
			CompactionUpdate: &sdk.SessionCompactionUpdate{
				CompactionId: "compaction-2", Status: sdk.CompactionStatusInProgress, SessionUpdate: "compaction_update",
			},
		}})
		assertSessionUpdates(t, tr.translate(compactionDiagnostic("done", "", ""), caps), []sdk.SessionUpdate{{
			CompactionUpdate: &sdk.SessionCompactionUpdate{
				CompactionId: "compaction-2", Status: sdk.CompactionStatusCompleted, SessionUpdate: "compaction_update",
			},
		}})
	})

	t.Run("status mapping without start", func(t *testing.T) {
		tests := []struct {
			name       string
			severity   string
			result     string
			wantStatus sdk.CompactionStatus
			wantSum    bool
		}{
			{name: "completed", severity: "warning", wantStatus: sdk.CompactionStatusCompleted, wantSum: true},
			{name: "failed", severity: "skipped", result: output.CompactionResultFailed, wantStatus: sdk.CompactionStatusFailed},
			{name: "cancelled", severity: "skipped", wantStatus: sdk.CompactionStatusCancelled},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				var tr eventTranslation
				payload := output.ContextDiagnosticsEvent{
					Kind: "compaction", Severity: tt.severity, CompactionResult: tt.result, SummaryPreview: "preview",
				}
				got := tr.translate(output.NewContextDiagnosticsEvent(payload), caps)
				wantLen := 1
				if tt.wantSum {
					wantLen = 2
				}
				if len(got) != wantLen {
					t.Fatalf("update count = %d, want %d", len(got), wantLen)
				}
				if tt.wantSum {
					chunk := got[0].CompactionSummaryChunk
					if chunk == nil || chunk.CompactionId != "compaction-1" {
						t.Fatalf("summary chunk = %+v, want compaction-1", got[0])
					}
				}
				update := got[len(got)-1].CompactionUpdate
				if update == nil || update.Status != tt.wantStatus || update.CompactionId != "compaction-1" {
					t.Fatalf("compaction update = %+v, want id compaction-1 status %s", got[len(got)-1], tt.wantStatus)
				}
			})
		}
	})
}

func TestEventTranslationCompactionToolFallback(t *testing.T) {
	t.Parallel()
	caps := clientCapabilities{}

	t.Run("lifecycle", func(t *testing.T) {
		var tr eventTranslation
		start := compactionDiagnostic("compacting", "", "")
		wantStart := []sdk.SessionUpdate{sdk.StartToolCall("compaction-1", compactionToolTitle,
			sdk.WithStartKind(sdk.ToolKindOther),
			sdk.WithStartStatus(sdk.ToolCallStatusInProgress))}
		assertSessionUpdates(t, tr.translate(start, caps), wantStart)
		assertSessionUpdates(t, tr.translate(start, caps), nil)

		done := compactionDiagnostic("info", "kept preview", "full summary")
		wantDone := []sdk.SessionUpdate{sdk.UpdateToolCall("compaction-1",
			sdk.WithUpdateStatus(sdk.ToolCallStatusCompleted),
			sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock("kept preview"))}))}
		assertSessionUpdates(t, tr.translate(done, caps), wantDone)

		assertSessionUpdates(t, tr.translate(start, caps), []sdk.SessionUpdate{sdk.StartToolCall("compaction-2", compactionToolTitle,
			sdk.WithStartKind(sdk.ToolKindOther),
			sdk.WithStartStatus(sdk.ToolCallStatusInProgress))})
		failed := output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind: "compaction", Severity: "skipped", CompactionResult: output.CompactionResultFailed,
		})
		wantFailed := []sdk.SessionUpdate{sdk.UpdateToolCall("compaction-2",
			sdk.WithUpdateStatus(sdk.ToolCallStatusFailed),
			sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock("compaction failed"))}))}
		assertSessionUpdates(t, tr.translate(failed, caps), wantFailed)
	})

	t.Run("finish without start", func(t *testing.T) {
		var tr eventTranslation
		got := tr.translate(compactionDiagnostic("info", "standalone", "summary"), caps)
		want := []sdk.SessionUpdate{
			sdk.StartToolCall("compaction-1", compactionToolTitle,
				sdk.WithStartKind(sdk.ToolKindOther),
				sdk.WithStartStatus(sdk.ToolCallStatusInProgress)),
			sdk.UpdateToolCall("compaction-1",
				sdk.WithUpdateStatus(sdk.ToolCallStatusCompleted),
				sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock("standalone"))})),
		}
		assertSessionUpdates(t, got, want)
	})

	t.Run("cancelled", func(t *testing.T) {
		var tr eventTranslation
		got := tr.translate(compactionDiagnostic("skipped", "", ""), caps)
		want := []sdk.SessionUpdate{
			sdk.StartToolCall("compaction-1", compactionToolTitle,
				sdk.WithStartKind(sdk.ToolKindOther),
				sdk.WithStartStatus(sdk.ToolCallStatusInProgress)),
			sdk.UpdateToolCall("compaction-1",
				sdk.WithUpdateStatus(sdk.ToolCallStatusCompleted),
				sdk.WithUpdateContent([]sdk.ToolCallContent{sdk.ToolContent(sdk.TextBlock("compaction skipped"))})),
		}
		assertSessionUpdates(t, got, want)
	})
}

func TestEventTranslationMCPStatusFailures(t *testing.T) {
	t.Parallel()
	event := output.NewMCPStatusEvent(true, map[string]output.MCPServerState{
		"beta":    {State: mcpStateUnavailable, Transport: "http", Error: "boom secret-token-123"},
		"alpha":   {State: mcpStateFailed, Transport: "stdio", Error: "connect secret=abc123"},
		"gamma":   {State: "connected", Transport: "stdio"},
		"delta":   {State: "connecting", Transport: "stdio"},
		"epsilon": {State: "disabled"},
	}, nil)

	t.Run("notices capability", func(t *testing.T) {
		var tr eventTranslation
		got := tr.translate(event, clientCapabilities{notices: true})
		want := []sdk.SessionUpdate{
			{Notice: &sdk.SessionUpdateNotice{
				Title: "MCP server \"alpha\" failed to connect", Severity: sdk.NoticeSeverityError, SessionUpdate: "notice",
			}},
			{Notice: &sdk.SessionUpdateNotice{
				Title: "MCP server \"beta\" is unavailable", Severity: sdk.NoticeSeverityWarning, SessionUpdate: "notice",
			}},
		}
		assertSessionUpdates(t, got, want)
		assertNoMCPSecrets(t, got)
	})

	t.Run("agent message fallback", func(t *testing.T) {
		var tr eventTranslation
		got := tr.translate(event, clientCapabilities{})
		want := []sdk.SessionUpdate{
			sdk.UpdateAgentMessageText("MCP server \"alpha\" failed to connect"),
			sdk.UpdateAgentMessageText("MCP server \"beta\" is unavailable"),
		}
		assertSessionUpdates(t, got, want)
		assertNoMCPSecrets(t, got)
	})

	t.Run("no failures", func(t *testing.T) {
		var tr eventTranslation
		healthy := output.NewMCPStatusEvent(true, map[string]output.MCPServerState{
			"alpha": {State: "connected"},
			"beta":  {State: "connecting"},
		}, nil)
		assertSessionUpdates(t, tr.translate(healthy, clientCapabilities{notices: true}), nil)
		assertSessionUpdates(t, tr.translate(output.NewMCPStatusEvent(true, nil, nil), clientCapabilities{notices: true}), nil)
		assertSessionUpdates(t, tr.translate(output.Event{Type: output.EventTypeMCPStatus, Payload: "wrong"}, clientCapabilities{}), nil)
	})
}

func assertNoMCPSecrets(t *testing.T, updates []sdk.SessionUpdate) {
	t.Helper()
	data, err := json.Marshal(updates)
	if err != nil {
		t.Fatalf("marshal updates: %v", err)
	}
	for _, secret := range []string{"secret-token-123", "secret=abc123", "boom"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("updates %s echoed MCP error secret %q", data, secret)
		}
	}
}

func TestEventTranslationQuietAndUnmapped(t *testing.T) {
	t.Parallel()
	caps := clientCapabilities{compaction: true, notices: true}
	var tr eventTranslation

	unmapped := []output.Event{
		output.NewRunStartedEvent("interactive", "model", "", 0, 0),
		output.NewToolCallStartedEvent(1, "read", "call-1", nil),
		output.NewConversationStateEvent("idle", false, 0, false),
		output.NewStopReasonEvent(1, "complete", nil),
		output.NewReplayStartedEvent(),
		output.NewReplayFinishedEvent(),
		{Type: output.EventTypeModelCallFinished, Payload: "wrong"},
		{Type: output.EventTypeUserInput, Payload: "wrong"},
	}
	for _, ev := range unmapped {
		assertSessionUpdates(t, tr.translate(ev, caps), nil)
	}

	scopedBudget := output.WithAgentScope(
		output.NewContextDiagnosticsEvent(output.ContextDiagnosticsEvent{
			Kind: "budget", PromptTokens: 400, ContextWindow: 1000,
		}), "child-1")
	assertSessionUpdates(t, tr.translate(scopedBudget, caps), nil)
	assertSessionUpdates(t, tr.translate(
		output.NewModelCallFinishedEvent(output.ModelCallFinishedParams{PromptTokens: 400}), caps), nil)
}
