package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestResponsesStreamTerminalEvents(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		wantErr    string
		wantRetry  bool
		wantFinish string
		wantText   string
	}{
		{
			name: "incomplete carries finish reason",
			body: "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n" +
				"data: {\"type\":\"response.incomplete\",\"response\":{\"output\":[],\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
			wantFinish: "length",
			wantText:   "partial",
		},
		{
			name:    "failed with message and code",
			body:    "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"invalid_prompt\",\"message\":\"prompt rejected\"}}}\n\n",
			wantErr: "prompt rejected (code invalid_prompt)",
		},
		{
			name:      "failed with transient server error retries",
			body:      "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"server_error\",\"message\":\"model exploded\"}}}\n\n",
			wantErr:   "model exploded (code server_error)",
			wantRetry: true,
		},
		{
			name:      "failed with rate limit retries",
			body:      "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\",\"error\":{\"code\":\"rate_limit_exceeded\",\"message\":\"slow down\"}}}\n\n",
			wantErr:   "slow down",
			wantRetry: true,
		},
		{
			name:    "failed without error object",
			body:    "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n",
			wantErr: "responses stream failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chunks, err := collectResponsesStreamChunks(t, strings.NewReader(tt.body))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
				}
				if !errors.Is(err, errResponsesStreamFailed) && !errors.Is(err, errResponsesStreamFailedTransient) {
					t.Fatalf("error %v does not wrap a responses-failed sentinel", err)
				}
				if decision := classifyProviderError(context.Background(), err, time.Second); decision.retry != tt.wantRetry {
					t.Fatalf("classifyProviderError retry = %v, want %v: %v", decision.retry, tt.wantRetry, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("error = %v, want nil", err)
			}
			final := chunks[len(chunks)-1]
			if !final.Done {
				t.Fatal("final chunk Done = false, want true")
			}
			if final.FinishReason != tt.wantFinish {
				t.Fatalf("FinishReason = %q, want %q", final.FinishReason, tt.wantFinish)
			}
			if final.Delta.Content != tt.wantText {
				t.Fatalf("content = %q, want %q", final.Delta.Content, tt.wantText)
			}
		})
	}
}

func TestClassifyProviderErrorFailedResponseIgnoresRetryableText(t *testing.T) {
	var resp responsesResponse
	if err := json.Unmarshal([]byte(`{"error":{"message":"upstream timeout while generating"}}`), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	err := responsesFailedError(resp)
	if decision := classifyProviderError(context.Background(), err, time.Second); decision.retry {
		t.Fatalf("retry = true, want false for %v", err)
	}
}
