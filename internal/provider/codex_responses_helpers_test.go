package provider

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestResponsesStreamEventError(t *testing.T) {
	tests := []struct {
		name       string
		frame      string
		wantStatus int
		wantHeader string
		wantText   string
	}{
		{
			name:  "frame without error is nil",
			frame: `{"type":"response.completed","response":{}}`,
		},
		{
			name:       "status frame becomes HTTPError",
			frame:      `{"type":"error","status":503,"error":{"message":"overloaded"},"headers":{"Retry-After":"7"}}`,
			wantStatus: http.StatusServiceUnavailable,
			wantHeader: "7",
		},
		{
			name:       "status_code frame becomes HTTPError",
			frame:      `{"type":"error","status_code":"429","error":{"message":"slow down"}}`,
			wantStatus: http.StatusTooManyRequests,
		},
		{
			name:     "below-400 status falls back to message",
			frame:    `{"type":"error","status":200,"error":{"message":"teapot"}}`,
			wantText: "responses stream error: teapot",
		},
		{
			name:     "message-only error",
			frame:    `{"type":"error","error":{"message":"boom"}}`,
			wantText: "responses stream error: boom",
		},
		{
			name:     "code-only error",
			frame:    `{"type":"error","error":{"code":"server_error"}}`,
			wantText: "responses stream error",
		},
		{
			name:     "bare error object",
			frame:    `{"type":"error","error":{}}`,
			wantText: "responses stream error",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, err := decodeResponsesStreamEventText(tt.frame)
			if err != nil {
				t.Fatalf("decode frame: %v", err)
			}
			err = responsesStreamEventError(payload, tt.frame)
			if tt.wantStatus == 0 && tt.wantText == "" {
				if err != nil {
					t.Fatalf("responsesStreamEventError() = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("responsesStreamEventError() = nil, want error")
			}
			var httpErr *HTTPError
			if tt.wantStatus > 0 {
				if !errors.As(err, &httpErr) {
					t.Fatalf("error type = %T, want *HTTPError", err)
				}
				if httpErr.StatusCode != tt.wantStatus {
					t.Fatalf("StatusCode = %d, want %d", httpErr.StatusCode, tt.wantStatus)
				}
				wantStatus := fmt.Sprintf("%d %s", tt.wantStatus, http.StatusText(tt.wantStatus))
				if httpErr.Status != wantStatus {
					t.Fatalf("Status = %q, want %q", httpErr.Status, wantStatus)
				}
				if httpErr.Body != tt.frame {
					t.Fatalf("Body = %q, want frame %q", httpErr.Body, tt.frame)
				}
				if got := httpErr.Header.Get("Retry-After"); got != tt.wantHeader {
					t.Fatalf("Retry-After header = %q, want %q", got, tt.wantHeader)
				}
				return
			}
			if errors.As(err, &httpErr) {
				t.Fatalf("error type = %T, want plain stream error", err)
			}
			if err.Error() != tt.wantText {
				t.Fatalf("error = %q, want %q", err.Error(), tt.wantText)
			}
		})
	}
}

func TestDispatchResponsesStreamEvent(t *testing.T) {
	tests := []struct {
		name      string
		frame     string
		wantDone  bool
		wantErr   string
		wantErrIs error
		check     func(t *testing.T, state *responsesStreamState, chunks []ChatChunk)
	}{
		{
			name:  "unknown event type is ignored",
			frame: `{"type":"response.unknown","delta":"ignored"}`,
			check: func(t *testing.T, state *responsesStreamState, chunks []ChatChunk) {
				t.Helper()
				if len(state.ledger) != 0 || len(chunks) != 0 {
					t.Fatalf("ledger = %#v, chunks = %#v", state.ledger, chunks)
				}
			},
		},
		{
			name:  "added message records phase and cursor",
			frame: `{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"m1","phase":"commentary"}}`,
			check: func(t *testing.T, state *responsesStreamState, chunks []ChatChunk) {
				t.Helper()
				if len(state.ledger) != 1 || state.ledger[0].itemID != "m1" || state.ledger[0].phase != "commentary" {
					t.Fatalf("ledger = %#v", state.ledger)
				}
				if state.current == nil || *state.current != 0 {
					t.Fatalf("current = %v, want 0", state.current)
				}
				if len(chunks) != 0 {
					t.Fatalf("chunks = %#v, want none", chunks)
				}
			},
		},
		{
			name:  "text delta emits assistant chunk",
			frame: `{"type":"response.output_text.delta","item_id":"m1","output_index":0,"delta":"hi"}`,
			check: func(t *testing.T, _ *responsesStreamState, chunks []ChatChunk) {
				t.Helper()
				if len(chunks) != 1 || chunks[0].Delta.Content != "hi" || chunks[0].Delta.Role != MessageRoleAssistant {
					t.Fatalf("chunks = %#v", chunks)
				}
			},
		},
		{
			name:  "text done fills the index part",
			frame: `{"type":"response.output_text.done","item_id":"m1","content_index":0,"text":"hello"}`,
			check: func(t *testing.T, state *responsesStreamState, _ []ChatChunk) {
				t.Helper()
				if _, _, content := state.projected(); content != "hello" {
					t.Fatalf("content = %q, want %q", content, "hello")
				}
			},
		},
		{
			name:  "reasoning delta emits thinking",
			frame: `{"type":"response.reasoning_summary_text.delta","delta":"hmm"}`,
			check: func(t *testing.T, state *responsesStreamState, chunks []ChatChunk) {
				t.Helper()
				if len(chunks) != 1 || chunks[0].Thinking != "hmm" || !state.sawThinking {
					t.Fatalf("chunks = %#v, sawThinking = %v", chunks, state.sawThinking)
				}
			},
		},
		{
			name:  "reasoning summary part sets separator",
			frame: `{"type":"response.reasoning_summary_part.added"}`,
			check: func(t *testing.T, state *responsesStreamState, chunks []ChatChunk) {
				t.Helper()
				if !state.pendingThinkingSeparator || len(chunks) != 0 {
					t.Fatalf("pendingThinkingSeparator = %v, chunks = %#v", state.pendingThinkingSeparator, chunks)
				}
			},
		},
		{
			name:  "reasoning summary done sets separator",
			frame: `{"type":"response.reasoning_summary_text.done"}`,
			check: func(t *testing.T, state *responsesStreamState, chunks []ChatChunk) {
				t.Helper()
				if !state.pendingThinkingSeparator || len(chunks) != 0 {
					t.Fatalf("pendingThinkingSeparator = %v, chunks = %#v", state.pendingThinkingSeparator, chunks)
				}
			},
		},
		{
			name:  "item done message records content and phase",
			frame: `{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"m1","phase":"final","content":[{"type":"output_text","text":"answer"}]}}`,
			check: func(t *testing.T, state *responsesStreamState, _ []ChatChunk) {
				t.Helper()
				blocks, _, content := state.projected()
				if content != "answer" || len(blocks) != 1 || blocks[0].Phase != "final" {
					t.Fatalf("blocks = %#v, content = %q", blocks, content)
				}
			},
		},
		{
			name:     "completed marks done and finish reason",
			frame:    `{"type":"response.completed","response":{"output":[]}}`,
			wantDone: true,
			check: func(t *testing.T, state *responsesStreamState, _ []ChatChunk) {
				t.Helper()
				if !state.sawDone || state.finishReason != "stop" {
					t.Fatalf("sawDone = %v, finishReason = %q", state.sawDone, state.finishReason)
				}
			},
		},
		{
			name:     "incomplete maps finish reason",
			frame:    `{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`,
			wantDone: true,
			check: func(t *testing.T, state *responsesStreamState, _ []ChatChunk) {
				t.Helper()
				if !state.sawDone || state.finishReason != "length" {
					t.Fatalf("sawDone = %v, finishReason = %q", state.sawDone, state.finishReason)
				}
			},
		},
		{
			name:      "failed returns terminal sentinel error",
			frame:     `{"type":"response.failed","response":{"error":{"message":"provider failed"}}}`,
			wantErr:   "provider failed",
			wantErrIs: errResponsesStreamFailed,
			check: func(t *testing.T, state *responsesStreamState, chunks []ChatChunk) {
				t.Helper()
				if state.finishReason != "" || len(chunks) != 0 {
					t.Fatalf("finishReason = %q, chunks = %#v", state.finishReason, chunks)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			payload, err := decodeResponsesStreamEventText(tt.frame)
			if err != nil {
				t.Fatalf("decode frame: %v", err)
			}
			state := responsesStreamState{}
			var chunks []ChatChunk
			done, err := dispatchResponsesStreamEvent(&state, payload, func(chunk ChatChunk) error {
				chunks = append(chunks, chunk)
				return nil
			})
			if tt.wantErr != "" || tt.wantErrIs != nil {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("dispatch error = %v, want containing %q", err, tt.wantErr)
				}
				if tt.wantErrIs != nil && !errors.Is(err, tt.wantErrIs) {
					t.Fatalf("dispatch error = %v, want %v", err, tt.wantErrIs)
				}
			} else if err != nil {
				t.Fatalf("dispatch error = %v", err)
			}
			if done != tt.wantDone {
				t.Fatalf("done = %v, want %v", done, tt.wantDone)
			}
			tt.check(t, &state, chunks)
		})
	}
}

func TestHandleResponsesOutputItemAdded(t *testing.T) {
	t.Run("ignores items that are neither message nor function call", func(t *testing.T) {
		state := responsesStreamState{}
		payload := responsesStreamEvent{OutputIndex: intPointer(0), Item: responsesItem{Type: "reasoning", ID: "r1"}}
		if err := handleResponsesOutputItemAdded(&state, payload); err != nil {
			t.Fatalf("handleResponsesOutputItemAdded() error = %v", err)
		}
		if len(state.ledger) != 0 || state.current != nil {
			t.Fatalf("ledger = %#v, current = %v", state.ledger, state.current)
		}
	})

	t.Run("records message phase and binds cursor", func(t *testing.T) {
		state := responsesStreamState{}
		payload := responsesStreamEvent{OutputIndex: intPointer(0), Item: responsesItem{Type: "message", ID: "m1", Phase: "commentary"}}
		if err := handleResponsesOutputItemAdded(&state, payload); err != nil {
			t.Fatalf("handleResponsesOutputItemAdded() error = %v", err)
		}
		if len(state.ledger) != 1 || state.ledger[0].itemID != "m1" || state.ledger[0].phase != "commentary" {
			t.Fatalf("ledger = %#v", state.ledger)
		}
		if state.current == nil || *state.current != 0 {
			t.Fatalf("current = %v, want 0", state.current)
		}
	})

	t.Run("added event without phase preserves the recorded phase", func(t *testing.T) {
		state := responsesStreamState{}
		first := responsesStreamEvent{OutputIndex: intPointer(0), Item: responsesItem{Type: "message", ID: "m1", Phase: "commentary"}}
		if err := handleResponsesOutputItemAdded(&state, first); err != nil {
			t.Fatalf("first handleResponsesOutputItemAdded() error = %v", err)
		}
		second := responsesStreamEvent{OutputIndex: intPointer(0), Item: responsesItem{Type: "message", ID: "m1"}}
		if err := handleResponsesOutputItemAdded(&state, second); err != nil {
			t.Fatalf("second handleResponsesOutputItemAdded() error = %v", err)
		}
		if len(state.ledger) != 1 || state.ledger[0].phase != "commentary" {
			t.Fatalf("ledger = %#v, want one entry with phase commentary", state.ledger)
		}
	})

	t.Run("function call records call id and closes cursor", func(t *testing.T) {
		state := responsesStreamState{}
		payload := responsesStreamEvent{OutputIndex: intPointer(0), Item: responsesItem{Type: "function_call", ID: "fc1", CallID: "c1"}}
		if err := handleResponsesOutputItemAdded(&state, payload); err != nil {
			t.Fatalf("handleResponsesOutputItemAdded() error = %v", err)
		}
		if len(state.ledger) != 1 || state.ledger[0].kind != "function_call" || state.ledger[0].itemID != "fc1" || state.ledger[0].callID != "c1" {
			t.Fatalf("ledger = %#v", state.ledger)
		}
		if state.current != nil {
			t.Fatalf("current = %v, want nil closed boundary", *state.current)
		}
	})

	t.Run("conflicting call id returns identity error", func(t *testing.T) {
		state := responsesStreamState{ledger: []responsesLedgerEntry{{kind: "function_call", outputIndex: intPointer(0), callID: "c1"}}}
		payload := responsesStreamEvent{OutputIndex: intPointer(0), Item: responsesItem{Type: "function_call", CallID: "c2"}}
		err := handleResponsesOutputItemAdded(&state, payload)
		if err == nil || err.Error() != "conflicting Codex item kind or identity" {
			t.Fatalf("handleResponsesOutputItemAdded() error = %v, want conflicting Codex item kind or identity", err)
		}
	})
}

func TestNextResponsesBlockCall(t *testing.T) {
	calls := []ToolCall{{
		ID: "call-a", Name: "a",
	}, {
		ID: "call-b", Name: "b",
	}, {
		ID: "call-c", Name: "c",
	}}
	tests := []struct {
		name      string
		block     CodexMessageBlock
		used      []bool
		callIndex int
		wantFound int
		wantNext  int
	}{
		{
			name:      "call id match leaves order cursor",
			block:     CodexMessageBlock{Kind: "function_call", CallID: "call-c"},
			used:      []bool{false, false, false},
			callIndex: 1,
			wantFound: 2,
			wantNext:  1,
		},
		{
			name:      "used slot is skipped for call id match",
			block:     CodexMessageBlock{Kind: "function_call", CallID: "call-b"},
			used:      []bool{false, true, false},
			callIndex: 0,
			wantFound: -1,
			wantNext:  0,
		},
		{
			name:      "ordered match takes the current slot",
			block:     CodexMessageBlock{Kind: "function_call"},
			used:      []bool{false, false, false},
			callIndex: 0,
			wantFound: 0,
			wantNext:  1,
		},
		{
			name:      "ordered match skips used calls",
			block:     CodexMessageBlock{Kind: "function_call"},
			used:      []bool{true, true, false},
			callIndex: 0,
			wantFound: 2,
			wantNext:  3,
		},
		{
			name:      "no ordered match when every call is used",
			block:     CodexMessageBlock{Kind: "function_call"},
			used:      []bool{true, true, true},
			callIndex: 0,
			wantFound: -1,
			wantNext:  3,
		},
		{
			name:      "no ordered match past the end",
			block:     CodexMessageBlock{Kind: "function_call"},
			used:      []bool{false, false, false},
			callIndex: 3,
			wantFound: -1,
			wantNext:  3,
		},
		{
			name:      "no call id match",
			block:     CodexMessageBlock{Kind: "function_call", CallID: "missing"},
			used:      []bool{false, false, false},
			callIndex: 1,
			wantFound: -1,
			wantNext:  1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			found, next := nextResponsesBlockCall(tt.block, calls, tt.used, tt.callIndex)
			if found != tt.wantFound || next != tt.wantNext {
				t.Fatalf("nextResponsesBlockCall() = (%d, %d), want (%d, %d)", found, next, tt.wantFound, tt.wantNext)
			}
		})
	}
}

func TestResponsesOutputMetadata(t *testing.T) {
	single := []CodexMessageBlock{{Kind: "message", Text: "only"}}
	multiple := []CodexMessageBlock{{Kind: "message", Text: "first"}, {Kind: "function_call", CallID: "c1"}}
	phased := []CodexMessageBlock{{Kind: "message", Phase: "commentary", Text: "note"}}
	tests := []struct {
		name         string
		blocks       []CodexMessageBlock
		reasoningID  string
		sawReasoning bool
		want         *MessageProviderMetadata
	}{
		{
			name:   "single unphased block is omitted",
			blocks: single,
		},
		{
			name:        "single unphased block drops an unused reasoning id",
			blocks:      single,
			reasoningID: "rs_1",
		},
		{
			name:   "multiple blocks are kept",
			blocks: multiple,
			want:   &MessageProviderMetadata{Codex: &CodexMessageMetadata{Blocks: multiple}},
		},
		{
			name:   "single phased block is kept",
			blocks: phased,
			want:   &MessageProviderMetadata{Codex: &CodexMessageMetadata{Blocks: phased}},
		},
		{
			name:         "reasoning id is kept with reasoning text",
			reasoningID:  "rs_1",
			sawReasoning: true,
			want:         &MessageProviderMetadata{Codex: &CodexMessageMetadata{ReasoningID: "rs_1"}},
		},
		{
			name:        "reasoning id without reasoning text is omitted",
			reasoningID: "rs_1",
		},
		{
			name:         "phase and reasoning id are combined",
			blocks:       phased,
			reasoningID:  "rs_1",
			sawReasoning: true,
			want:         &MessageProviderMetadata{Codex: &CodexMessageMetadata{ReasoningID: "rs_1", Blocks: phased}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := responsesOutputMetadata(tt.blocks, tt.reasoningID, tt.sawReasoning)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("responsesOutputMetadata() = %#v, want %#v", got, tt.want)
			}
		})
	}
}
