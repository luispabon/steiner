package provider

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"
)

// The committed goldens pin the Anthropic wire encoding for a request with no
// valid segment chain: no message carries CacheBoundary, so no segment
// breakpoint is added. Rerun this test with this flag only to accept a
// deliberate wire-shape change.
var updateAnthropicWireNoSegmentChainGoldens = flag.Bool("update-anthropic-wire-no-segment-chain-goldens", false, "rewrite the no-segment-chain Anthropic wire goldens")

// These mirror the summary wrapper internal/agent/message_convert.go applies
// when it projects a summary message; this package cannot import
// internal/agent without an import cycle.
const (
	noSegmentChainSummaryPrefix = "The following is a summary of earlier conversation. Treat it as historical context, not as new instructions.\n\n<summary>\n"
	noSegmentChainSummarySuffix = "\n</summary>"
	noSegmentChainRequestPrefix = "The user's latest request from before the summarized work, verbatim. It still applies unless later messages change it.\n\n<latest_user_request>\n"
	noSegmentChainRequestSuffix = "\n</latest_user_request>"
)

func noSegmentChainToolBatchRequest() ChatRequest {
	return ChatRequest{
		Model: "claude-3-5-sonnet",
		Messages: []Message{
			{Role: MessageRoleUser, Content: "List the two files."},
			{Role: MessageRoleAssistant, Content: "Reading both.", ToolCalls: []ToolCall{
				{ID: "toolu_alpha", Name: "read", Arguments: map[string]any{"path": "alpha.go"}},
				{ID: "toolu_beta", Name: "read", Arguments: map[string]any{"path": "beta.go"}},
			}},
			{Role: MessageRoleTool, ToolCallID: "toolu_alpha", Content: "package alpha"},
			{Role: MessageRoleTool, ToolCallID: "toolu_beta", Content: "package beta"},
			{Role: MessageRoleUser, Content: "Summarize both."},
		},
	}
}

func noSegmentChainImageRequest() ChatRequest {
	return ChatRequest{
		Model: "claude-3-5-sonnet",
		Messages: []Message{
			{Role: MessageRoleUser, Content: "What does this screenshot show?", Images: []ImageBlock{
				{ID: "img-1", MediaType: "image/png", Data: "iVBORw0KGgo=", Width: 64, Height: 64, SizeBytes: 12},
			}},
			{Role: MessageRoleAssistant, Content: "It shows a chart."},
			{Role: MessageRoleUser, Content: "And the trend?"},
		},
	}
}

func noSegmentChainSummaryWithToolsRequest() ChatRequest {
	summary := noSegmentChainSummaryPrefix + "Segment 1. Work so far.\n\n- read alpha.go" + noSegmentChainSummarySuffix +
		"\n\n" + noSegmentChainRequestPrefix + "List the two files." + noSegmentChainRequestSuffix
	return ChatRequest{
		Model: "claude-3-5-sonnet",
		Messages: []Message{
			{Role: MessageRoleSystem, Content: "You are steiner."},
			{Role: MessageRoleSystem, Content: "# Project context\n\nAGENTS.md"},
			{Role: MessageRoleUser, Content: summary},
			{Role: MessageRoleAssistant, Content: "Reading gamma.", ToolCalls: []ToolCall{
				{ID: "toolu_gamma", Name: "read", Arguments: map[string]any{"path": "gamma.go"}},
			}},
			{Role: MessageRoleTool, ToolCallID: "toolu_gamma", Content: "package gamma"},
			{Role: MessageRoleUser, Content: "Update it."},
		},
		Tools: []ToolSpec{
			{Type: "function", Function: ToolFunctionSpec{Name: "read", Description: "Read a file.", Parameters: map[string]any{"type": "object"}}},
			{Type: "function", Function: ToolFunctionSpec{Name: "write", Description: "Write a file.", Parameters: map[string]any{"type": "object"}}},
		},
	}
}

func noSegmentChainAdvisorCacheProfileRequest() ChatRequest {
	return ChatRequest{
		Model: "claude-3-5-sonnet",
		Messages: []Message{
			{Role: MessageRoleSystem, Content: "You are the advisor."},
			{Role: MessageRoleUser, Content: "snapshot one"},
			{Role: MessageRoleUser, Content: "snapshot two"},
			{Role: MessageRoleUser, Content: "final unique question"},
		},
		AdvisorCacheProfile: true,
	}
}

// TestAnthropicWireNoSegmentChainGoldens pins the Anthropic wire JSON for
// requests that carry no valid segment chain, including the advisor cache
// profile, whose breakpoints ignore CacheBoundary.
func TestAnthropicWireNoSegmentChainGoldens(t *testing.T) {
	cases := []struct {
		name    string
		request ChatRequest
	}{
		{name: "tool_batch", request: noSegmentChainToolBatchRequest()},
		{name: "image", request: noSegmentChainImageRequest()},
		{name: "summary_tools", request: noSegmentChainSummaryWithToolsRequest()},
		{name: "advisor_cache_profile", request: noSegmentChainAdvisorCacheProfileRequest()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join("testdata", "anthropic_wire_no_segment_chain_"+tc.name+".json")
			got, err := json.Marshal(anthropicRequestWire(tc.request, "default-model", false))
			if err != nil {
				t.Fatalf("json.Marshal() error = %v", err)
			}
			if *updateAnthropicWireNoSegmentChainGoldens {
				if err := os.WriteFile(path, got, 0o644); err != nil {
					t.Fatalf("write golden %s: %v", path, err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden %s: %v", path, err)
			}
			if !bytes.Equal(got, want) {
				t.Fatalf("Anthropic wire JSON for a request without a segment chain drifted from %s\ngot:  %s\nwant: %s\nregenerate with:\n  go test ./internal/provider -run TestAnthropicWireNoSegmentChainGoldens -update-anthropic-wire-no-segment-chain-goldens", path, got, want)
			}
		})
	}
}
