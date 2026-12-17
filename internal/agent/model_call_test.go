package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/usagestats"
)

type statefulFakeProvider struct {
	*fakeProvider
}

func (p *statefulFakeProvider) StatefulTranscript() bool { return true }

func TestExecuteChatRequestStatefulChatErrorDoesNotFallback(t *testing.T) {
	chatErr := errors.New("malformed tool arguments")
	base := &fakeProvider{
		chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
			return provider.ChatResponse{}, chatErr
		},
		streamFn: func(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
			t.Fatal("StreamChatCompletion should not be called")
			return nil, nil
		},
	}
	prov := &statefulFakeProvider{fakeProvider: base}
	var events []output.Event
	_, _, err := executeChatRequestWithOptions(context.Background(), prov, 3, provider.ChatRequest{Model: "test"}, prompt.ModelTokenBudget{}, output.SinkFunc(func(event output.Event) {
		events = append(events, event)
	}), nil, false, false, nil, chatExecOptions{}, nil)
	if !errors.Is(err, chatErr) {
		t.Fatalf("executeChatRequestWithOptions() error = %v, want original %v", err, chatErr)
	}
	if got := len(base.requests); got != 1 {
		t.Fatalf("provider calls = %d, want 1", got)
	}

	var responses []output.APIResponseEvent
	for _, event := range events {
		if event.Type != output.EventTypeAPIResponse {
			continue
		}
		response, ok := event.Payload.(output.APIResponseEvent)
		if !ok {
			t.Fatalf("API response payload type = %T", event.Payload)
		}
		responses = append(responses, response)
	}
	if len(responses) != 1 {
		t.Fatalf("API response events = %d, want 1", len(responses))
	}
	if responses[0].Error != chatErr.Error() {
		t.Fatalf("API response error = %q, want %q", responses[0].Error, chatErr.Error())
	}
}

func TestExecuteChatRequestStatelessChatErrorFallsBackToStream(t *testing.T) {
	chatErr := errors.New("non-stream request failed")
	stream := make(chan provider.ChatChunk, 1)
	stream <- provider.ChatChunk{Done: true, FinishReason: "stop", Delta: provider.Message{Content: "streamed"}}
	close(stream)
	prov := &fakeProvider{
		chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
			return provider.ChatResponse{}, chatErr
		},
		streamFn: func(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
			return stream, nil
		},
	}
	_, _, err := executeChatRequestWithOptions(context.Background(), prov, 3, provider.ChatRequest{Model: "test"}, prompt.ModelTokenBudget{}, output.NoopSink{}, nil, false, false, nil, chatExecOptions{}, nil)
	if err != nil {
		t.Fatalf("executeChatRequestWithOptions() error = %v", err)
	}
	if got := len(prov.requests); got != 2 {
		t.Fatalf("provider calls = %d, want 2", got)
	}
}

func TestCompleteModelCallEmitsAssistantChunkSource(t *testing.T) {
	chunks := make(chan provider.ChatChunk, 2)
	chunks <- provider.ChatChunk{
		Thinking: "reasoning",
		Delta:    provider.Message{Content: "hello"},
	}
	chunks <- provider.ChatChunk{
		Done:         true,
		FinishReason: "stop",
	}
	close(chunks)

	prov := &fakeProvider{
		streamFn: func(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
			return chunks, nil
		},
	}

	var events []output.Event
	budget := prompt.ModelTokenBudget{
		ContextSize:         4096,
		MaxCompletionTokens: 128,
	}
	_, _, err := completeModelCall(context.Background(), RunRequest{
		Provider:           prov,
		ModelBudget:        budget,
		Events:             output.SinkFunc(func(event output.Event) { events = append(events, event) }),
		StreamingPreferred: true,
	}, 2, provider.ChatRequest{Model: "test"}, nil, budget, nil)
	if err != nil {
		t.Fatalf("completeModelCall() error = %v", err)
	}

	var hasThinkingChunk, hasAssistantChunk bool
	for _, event := range events {
		switch payload := event.Payload.(type) {
		case output.ThinkingChunkEvent:
			hasThinkingChunk = true
			if payload.Source != output.ChunkSourceAssistant {
				t.Fatalf("thinking chunk source = %q, want %q", payload.Source, output.ChunkSourceAssistant)
			}
		case output.AssistantChunkEvent:
			hasAssistantChunk = true
			if payload.Source != output.ChunkSourceAssistant {
				t.Fatalf("assistant chunk source = %q, want %q", payload.Source, output.ChunkSourceAssistant)
			}
		}
	}

	if !hasThinkingChunk {
		t.Error("no ThinkingChunkEvent emitted")
	}
	if !hasAssistantChunk {
		t.Error("no AssistantChunkEvent emitted")
	}
}

// TestConsumeModelStreamPropagatesBackendState checks that a Done chunk's
// backend state and clear flag are copied into the response.
func TestConsumeModelStreamPropagatesBackendState(t *testing.T) {
	tests := []struct {
		name  string
		state json.RawMessage
		clear bool
	}{
		{name: "no state"},
		{name: "backend state", state: json.RawMessage(`{"version":1}`)},
		{name: "clear backend state", clear: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chunks := make(chan provider.ChatChunk, 1)
			chunks <- provider.ChatChunk{
				Done:              true,
				BackendState:      tc.state,
				ClearBackendState: tc.clear,
			}
			close(chunks)
			response, err := consumeModelStream(context.Background(), output.NoopSink{}, 1, chunks, output.ChunkSourceAssistant, nil)
			if err != nil {
				t.Fatalf("consumeModelStream() error = %v", err)
			}
			if string(response.BackendState) != string(tc.state) || response.ClearBackendState != tc.clear {
				t.Errorf("response state = %q clear = %v, want %q clear = %v", response.BackendState, response.ClearBackendState, tc.state, tc.clear)
			}
		})
	}
}

// TestCompleteModelCallStreamPropagatesBackendState checks that the streamed
// Done chunk's backend state reaches the ChatResponse returned by completeModelCall.
func TestCompleteModelCallStreamPropagatesBackendState(t *testing.T) {
	tests := []struct {
		name  string
		state json.RawMessage
		clear bool
	}{
		{name: "backend state", state: json.RawMessage(`{"version":1}`)},
		{name: "clear backend state", clear: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chunks := make(chan provider.ChatChunk, 1)
			chunks <- provider.ChatChunk{Done: true, FinishReason: "stop", BackendState: tc.state, ClearBackendState: tc.clear}
			close(chunks)
			prov := &fakeProvider{
				streamFn: func(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
					return chunks, nil
				},
			}
			budget := prompt.ModelTokenBudget{ContextSize: 4096, MaxCompletionTokens: 128}
			response, _, err := completeModelCall(context.Background(), RunRequest{
				Provider:           prov,
				ModelBudget:        budget,
				Events:             output.SinkFunc(func(output.Event) {}),
				StreamingPreferred: true,
			}, 2, provider.ChatRequest{Model: "test"}, nil, budget, nil)
			if err != nil {
				t.Fatalf("completeModelCall() error = %v", err)
			}
			if string(response.BackendState) != string(tc.state) || response.ClearBackendState != tc.clear {
				t.Errorf("response state = %q clear = %v, want %q clear = %v", response.BackendState, response.ClearBackendState, tc.state, tc.clear)
			}
		})
	}
}

func TestConsumeModelStreamFinalChunkContentReconciliation(t *testing.T) {
	tests := []struct {
		name            string
		streamed        string
		final           string
		want            string
		wantEmitted     string
		contentSnapshot bool
		codexMetadata   bool
	}{
		{name: "empty streamed content", final: "XAB", want: "XAB", wantEmitted: "XAB"},
		{name: "equal content", streamed: "AB", final: "AB", want: "AB"},
		{name: "final is superset", streamed: "AB", final: "ABC", want: "ABC", wantEmitted: "C"},
		{name: "snapshot extends streamed text", streamed: "AB", final: "ABC", want: "ABC", wantEmitted: "C", contentSnapshot: true},
		{name: "unrelated non-snapshot final appends", streamed: "AB", final: "XY", want: "ABXY", wantEmitted: "XY"},
		{name: "snapshot equal to streamed text", streamed: "AB", final: "AB", want: "AB", contentSnapshot: true},
		{name: "final is prefix", streamed: "ABC", final: "AB", want: "ABC"},
		{name: "snapshot shorter prefix", streamed: "ABC", final: "AB", want: "AB", contentSnapshot: true},
		{name: "empty snapshot clears content", streamed: "ABC", want: "", contentSnapshot: true},
		{name: "generic suffix final", streamed: "hel", final: "lo", want: "hello", wantEmitted: "lo"},
		{name: "snapshot divergent final without metadata", streamed: "AB", final: "XAB", want: "XAB", contentSnapshot: true},
		{name: "metadata alone keeps generic suffix behavior", streamed: "AB", final: "XAB", want: "ABXAB", wantEmitted: "XAB", codexMetadata: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chunks := make(chan provider.ChatChunk, 2)
			if tc.streamed != "" {
				chunks <- provider.ChatChunk{Delta: provider.Message{Content: tc.streamed}}
			}
			final := provider.Message{Content: tc.final}
			if tc.codexMetadata {
				final.ProviderMetadata = &provider.MessageProviderMetadata{Codex: &provider.CodexMessageMetadata{ReasoningID: "reasoning-id"}}
			}
			chunks <- provider.ChatChunk{
				Done:            true,
				Delta:           final,
				ContentSnapshot: tc.contentSnapshot,
			}
			close(chunks)

			var emitted []string
			response, err := consumeModelStream(context.Background(), output.SinkFunc(func(event output.Event) {
				if chunk, ok := event.Payload.(output.AssistantChunkEvent); ok {
					emitted = append(emitted, chunk.Content)
				}
			}), 1, chunks, output.ChunkSourceAssistant, nil)
			if err != nil {
				t.Fatalf("consumeModelStream() error = %v", err)
			}
			if response.Message.Content != tc.want {
				t.Errorf("Content = %q, want %q", response.Message.Content, tc.want)
			}
			if got, want := strings.Join(emitted, ""), tc.streamed+tc.wantEmitted; got != want {
				t.Errorf("emitted assistant chunks = %q, want %q", got, want)
			}
		})
	}
}

// TestStreamedDeltasThenSnapshotEmitTextOnce replays the Codex adapter's shape
// (deltas, a recovery suffix delta at completion, then a snapshot final) and
// asserts each character reaches the sink exactly once.
func TestStreamedDeltasThenSnapshotEmitTextOnce(t *testing.T) {
	chunks := make(chan provider.ChatChunk, 4)
	for _, delta := range []string{"I will ", "read it.", "\n\nDone."} {
		chunks <- provider.ChatChunk{Delta: provider.Message{Content: delta}}
	}
	chunks <- provider.ChatChunk{
		Done:            true,
		Delta:           provider.Message{Content: "I will read it.\n\nDone."},
		ContentSnapshot: true,
	}
	close(chunks)

	var emitted strings.Builder
	response, err := consumeModelStream(context.Background(), output.SinkFunc(func(event output.Event) {
		if chunk, ok := event.Payload.(output.AssistantChunkEvent); ok {
			emitted.WriteString(chunk.Content)
		}
	}), 1, chunks, output.ChunkSourceAssistant, nil)
	if err != nil {
		t.Fatalf("consumeModelStream() error = %v", err)
	}
	if want := "I will read it.\n\nDone."; emitted.String() != want || response.Message.Content != want {
		t.Errorf("emitted = %q, Content = %q, want both %q", emitted.String(), response.Message.Content, want)
	}
}

func TestConsumeModelStreamCopiesReasoningContent(t *testing.T) {
	tests := []struct {
		name                  string
		chunkReasoningContent string
		wantReasoningContent  string
	}{
		{
			name:                  "reasoning content copied from final chunk delta",
			chunkReasoningContent: "step by step reasoning",
			wantReasoningContent:  "step by step reasoning",
		},
		{
			name:                  "empty reasoning content leaves message unchanged",
			chunkReasoningContent: "",
			wantReasoningContent:  "",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			chunks := make(chan provider.ChatChunk, 1)
			chunks <- provider.ChatChunk{
				Done:         true,
				FinishReason: "stop",
				Delta:        provider.Message{ReasoningContent: tc.chunkReasoningContent},
			}
			close(chunks)
			response, err := consumeModelStream(context.Background(), output.NoopSink{}, 1, chunks, output.ChunkSourceAssistant, nil)
			if err != nil {
				t.Fatalf("consumeModelStream() error = %v", err)
			}
			if response.Message.ReasoningContent != tc.wantReasoningContent {
				t.Errorf("ReasoningContent=%q, want %q", response.Message.ReasoningContent, tc.wantReasoningContent)
			}
		})
	}
}

func TestCompleteModelCallRetriesHTTP400WithoutImages(t *testing.T) {
	prov := &fakeProvider{
		chatFn: func(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
			if len(req.Messages) == 0 {
				t.Fatal("request has no messages")
			}
			if len(req.Messages[0].Images) > 0 {
				return provider.ChatResponse{}, &provider.HTTPError{StatusCode: 400, Status: "400 Bad Request", Body: "image input is not supported for this model"}
			}
			return provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "ok"}}, nil
		},
	}
	var events []output.Event
	vision := true
	_, _, err := completeModelCall(context.Background(), RunRequest{
		Provider: prov,
		ResolvedModel: provider.ResolvedModel{
			Alias:  "test-model",
			Vision: &vision,
		},
		Events: output.SinkFunc(func(event output.Event) { events = append(events, event) }),
	}, 1, provider.ChatRequest{
		Model: "test-model",
		Messages: []provider.Message{{
			Role:    provider.MessageRoleUser,
			Content: "analyze",
			Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
		}},
	}, nil, prompt.ModelTokenBudget{}, nil)
	if err != nil {
		t.Fatalf("completeModelCall() error = %v", err)
	}
	if got := len(prov.requests); got != 3 {
		t.Fatalf("provider requests = %d, want 3", got)
	}
	if len(prov.requests[2].Messages[0].Images) != 0 {
		t.Fatal("retry request still contains images")
	}
	var sawFallback bool
	for _, event := range events {
		payload, ok := event.Payload.(output.ProviderDiagnosticEvent)
		if !ok {
			continue
		}
		if payload.Kind == "vision_fallback" {
			sawFallback = true
		}
	}
	if !sawFallback {
		t.Fatal("expected vision_fallback diagnostic event")
	}
}

func TestCompleteModelCallDoesNotRetryWithoutImages(t *testing.T) {
	prov := &fakeProvider{
		chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
			return provider.ChatResponse{}, &provider.HTTPError{StatusCode: 400, Status: "400 Bad Request"}
		},
	}
	_, _, err := completeModelCall(context.Background(), RunRequest{
		Provider: prov,
		ResolvedModel: provider.ResolvedModel{
			Alias: "test-model",
		},
	}, 1, provider.ChatRequest{
		Model: "test-model",
		Messages: []provider.Message{{
			Role:    provider.MessageRoleUser,
			Content: "analyze",
		}},
	}, nil, prompt.ModelTokenBudget{}, nil)
	if err == nil {
		t.Fatal("completeModelCall() error = nil, want HTTPError")
	}
	if got := len(prov.requests); got != 2 {
		t.Fatalf("provider requests = %d, want 2", got)
	}
}

func TestCompleteModelCallDoesNotRetryNon400(t *testing.T) {
	boom := errors.New("boom")
	prov := &fakeProvider{
		chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
			return provider.ChatResponse{}, boom
		},
	}
	_, _, err := completeModelCall(context.Background(), RunRequest{
		Provider: prov,
		ResolvedModel: provider.ResolvedModel{
			Alias: "test-model",
		},
	}, 1, provider.ChatRequest{
		Model: "test-model",
		Messages: []provider.Message{{
			Role:    provider.MessageRoleUser,
			Content: "analyze",
			Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
		}},
	}, nil, prompt.ModelTokenBudget{}, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("completeModelCall() error = %v, want %v", err, boom)
	}
	if got := len(prov.requests); got != 2 {
		t.Fatalf("provider requests = %d, want 2", got)
	}
}

type testRecorder struct {
	obs []usagestats.Observation
}

func (t *testRecorder) Record(o usagestats.Observation) {
	t.obs = append(t.obs, o)
}

func TestRecordModelUsage(t *testing.T) {
	tests := []struct {
		name      string
		usage     *provider.UsageStats
		recorder  usageRecorder
		kind      usagestats.CallKind
		wantCount int
	}{
		{
			name: "usage-bearing response records one observation",
			usage: &provider.UsageStats{
				PromptTokens:             100,
				CompletionTokens:         50,
				CacheReadInputTokens:     10,
				CacheCreationInputTokens: 5,
			},
			recorder:  &testRecorder{},
			wantCount: 1,
		},
		{
			name: "compaction call kind is recorded",
			usage: &provider.UsageStats{
				PromptTokens:             100,
				CompletionTokens:         50,
				CacheReadInputTokens:     10,
				CacheCreationInputTokens: 5,
			},
			recorder:  &testRecorder{},
			kind:      usagestats.CallKindCompaction,
			wantCount: 1,
		},
		{
			name:      "nil usage records nothing",
			usage:     nil,
			recorder:  &testRecorder{},
			wantCount: 0,
		},
		{
			name: "nil recorder records nothing",
			usage: &provider.UsageStats{
				PromptTokens:     100,
				CompletionTokens: 50,
			},
			recorder:  nil,
			wantCount: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := RunRequest{
				ResolvedModel: provider.ResolvedModel{
					ProviderAlias:         "gpt-4-test",
					EffectiveProviderType: config.ProviderTypeOpenAI,
					BackendModelID:        "gpt-4",
				},
				UsageRecorder: tc.recorder,
			}

			recordModelUsage(req, tc.usage, tc.kind)

			if tc.recorder == nil {
				return
			}

			tr, ok := tc.recorder.(*testRecorder)
			if !ok {
				return
			}

			if got := len(tr.obs); got != tc.wantCount {
				t.Errorf("observations count = %d, want %d", got, tc.wantCount)
			}

			if tc.wantCount > 0 {
				obs := tr.obs[0]
				if obs.PromptTokens != 100 {
					t.Errorf("PromptTokens = %d, want 100", obs.PromptTokens)
				}
				if obs.CompletionTokens != 50 {
					t.Errorf("CompletionTokens = %d, want 50", obs.CompletionTokens)
				}
				if obs.CacheReadTokens != 10 {
					t.Errorf("CacheReadTokens = %d, want 10", obs.CacheReadTokens)
				}
				if obs.CacheCreateTokens != 5 {
					t.Errorf("CacheCreateTokens = %d, want 5", obs.CacheCreateTokens)
				}
				if obs.ProviderAlias != "gpt-4-test" {
					t.Errorf("ProviderAlias = %q, want %q", obs.ProviderAlias, "gpt-4-test")
				}
				if obs.BackendModelID != "gpt-4" {
					t.Errorf("BackendModelID = %q, want %q", obs.BackendModelID, "gpt-4")
				}
				if obs.ProviderType != "openai" {
					t.Errorf("ProviderType = %q, want %q", obs.ProviderType, "openai")
				}
				if obs.CallKind != tc.kind {
					t.Errorf("CallKind = %v, want %v", obs.CallKind, tc.kind)
				}
			}
		})
	}
}

func TestRecordModelUsage_zeroValueUsageSourceIsParent(t *testing.T) {
	recorder := &testRecorder{}
	req := RunRequest{
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "gpt-4-test",
			EffectiveProviderType: config.ProviderTypeOpenAI,
			BackendModelID:        "gpt-4",
		},
		UsageRecorder: recorder,
	}

	recordModelUsage(req, &provider.UsageStats{PromptTokens: 100, CompletionTokens: 50}, usagestats.CallKindNormal)

	if len(recorder.obs) != 1 {
		t.Fatalf("observations count = %d, want 1", len(recorder.obs))
	}
	if got := recorder.obs[0].Source; got != usagestats.SourceParent {
		t.Errorf("Source = %v, want %v", got, usagestats.SourceParent)
	}
}

func TestCompleteModelCallRecordsNormalCallKind(t *testing.T) {
	recorder := &testRecorder{}
	prov := &fakeProvider{chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
		return provider.ChatResponse{
			Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "ok"},
			Usage:   &provider.UsageStats{PromptTokens: 10},
		}, nil
	}}

	_, _, err := completeModelCall(context.Background(), RunRequest{
		Provider:      prov,
		ResolvedModel: provider.ResolvedModel{Alias: "m", BackendModelID: "m"},
		UsageRecorder: recorder,
	}, 1, provider.ChatRequest{Model: "m"}, nil, prompt.ModelTokenBudget{}, nil)
	if err != nil {
		t.Fatalf("completeModelCall() error = %v", err)
	}
	if len(recorder.obs) != 1 {
		t.Fatalf("observations count = %d, want 1", len(recorder.obs))
	}
	if got := recorder.obs[0].CallKind; got != usagestats.CallKindNormal {
		t.Errorf("CallKind = %v, want %v", got, usagestats.CallKindNormal)
	}
}

func TestStreamRequiredDetection(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantTrue bool
	}{
		{
			name:     "detects stream required 400",
			err:      &provider.HTTPError{StatusCode: 400, Body: "Stream must be set to true"},
			wantTrue: true,
		},
		{
			name:     "detects stream required case insensitive",
			err:      &provider.HTTPError{StatusCode: 400, Body: "stream is required"},
			wantTrue: true,
		},
		{
			name:     "ignores non-400 errors",
			err:      &provider.HTTPError{StatusCode: 401, Body: "Stream must be set to true"},
			wantTrue: false,
		},
		{
			name:     "ignores 400 without stream message",
			err:      &provider.HTTPError{StatusCode: 400, Body: "invalid request"},
			wantTrue: false,
		},
		{
			name:     "ignores nil error",
			err:      nil,
			wantTrue: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := IsStreamRequiredError(tc.err)
			if got != tc.wantTrue {
				t.Errorf("IsStreamRequiredError() = %v, want %v", got, tc.wantTrue)
			}
		})
	}
}

func TestAdaptiveStreamFallback(t *testing.T) {
	var skipNonStream bool

	prov := &fakeProvider{
		chatFn: func(_ context.Context, _ provider.ChatRequest) (provider.ChatResponse, error) {
			return provider.ChatResponse{}, &provider.HTTPError{
				StatusCode: 400,
				Status:     "400 Bad Request",
				Body:       "Stream must be set to true",
			}
		},
		streamFn: func(_ context.Context, _ provider.ChatRequest) (<-chan provider.ChatChunk, error) {
			chunks := make(chan provider.ChatChunk, 2)
			chunks <- provider.ChatChunk{Delta: provider.Message{Content: "hello"}}
			chunks <- provider.ChatChunk{Done: true, FinishReason: "stop"}
			close(chunks)
			return chunks, nil
		},
	}

	var events []output.Event
	eventSink := output.SinkFunc(func(event output.Event) { events = append(events, event) })

	// First call should detect the error and set skipNonStream
	_, _, err := completeModelCall(context.Background(), RunRequest{
		Provider:           prov,
		ModelBudget:        prompt.ModelTokenBudget{},
		Events:             eventSink,
		StreamingPreferred: false,
	}, 1, provider.ChatRequest{Model: "test"}, nil, prompt.ModelTokenBudget{}, &skipNonStream)

	if err != nil {
		t.Fatalf("completeModelCall() error = %v", err)
	}

	if !skipNonStream {
		t.Error("skipNonStream flag not set after stream required error")
	}

	// Check that a diagnostic event was emitted
	var sawDiagnostic bool
	for _, event := range events {
		if payload, ok := event.Payload.(output.ProviderDiagnosticEvent); ok && payload.Kind == "stream_required" {
			sawDiagnostic = true
		}
	}
	if !sawDiagnostic {
		t.Error("expected stream_required diagnostic event")
	}

	// Second call with skipNonStream = true should skip non-stream attempt
	events = nil
	prov.requests = nil
	_, _, err = completeModelCall(context.Background(), RunRequest{
		Provider:           prov,
		ModelBudget:        prompt.ModelTokenBudget{},
		Events:             eventSink,
		StreamingPreferred: false,
	}, 2, provider.ChatRequest{Model: "test"}, nil, prompt.ModelTokenBudget{}, &skipNonStream)

	if err != nil {
		t.Fatalf("completeModelCall() error = %v", err)
	}

	// Should only have streaming request, not non-stream
	if len(prov.requests) != 1 {
		t.Fatalf("provider requests = %d, want 1 (streaming only)", len(prov.requests))
	}
}

func TestStreamPreservesTypedHTTPError(t *testing.T) {
	prov := &fakeProvider{
		streamFn: func(context.Context, provider.ChatRequest) (<-chan provider.ChatChunk, error) {
			chunks := make(chan provider.ChatChunk, 1)
			chunks <- provider.ChatChunk{
				Done:  true,
				Error: "unknown variant image_url",
				OriginalError: &provider.HTTPError{
					StatusCode: 400,
					Status:     "400 Bad Request",
					Body:       "unknown variant image_url",
				},
			}
			close(chunks)
			return chunks, nil
		},
	}

	_, _, err := completeModelCall(context.Background(), RunRequest{
		Provider: prov,
		ResolvedModel: provider.ResolvedModel{
			Alias: "test-model",
		},
		Events: output.SinkFunc(func(output.Event) {}),
	}, 1, provider.ChatRequest{Model: "test"}, nil, prompt.ModelTokenBudget{}, nil)

	if err == nil {
		t.Fatal("completeModelCall() error = nil, want HTTPError")
	}

	var httpErr *provider.HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("completeModelCall() error type = %T, want *HTTPError", err)
	}

	if httpErr.StatusCode != 400 {
		t.Errorf("HTTPError.StatusCode = %d, want 400", httpErr.StatusCode)
	}
	if !strings.Contains(httpErr.Body, "image_url") {
		t.Errorf("HTTPError.Body = %q, want to contain 'image_url'", httpErr.Body)
	}
}

func TestStripImagesIfVisionDisabledWithCapabilitiesHolder(t *testing.T) {
	tests := []struct {
		name             string
		capabilities     *VisionCapabilities
		alias            string
		messages         []provider.Message
		shouldStrip      bool
		expectDiagnostic bool
	}{
		{
			name:         "strips when capabilities holder says incapable",
			capabilities: visionCapWithIncapable("test-model"),
			alias:        "test-model",
			messages: []provider.Message{{
				Role:    provider.MessageRoleUser,
				Content: "analyze",
				Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
			}},
			shouldStrip:      true,
			expectDiagnostic: true,
		},
		{
			name:         "does not strip when capabilities holder says capable",
			capabilities: visionCapWithCapable("test-model"),
			alias:        "test-model",
			messages: []provider.Message{{
				Role:    provider.MessageRoleUser,
				Content: "analyze",
				Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
			}},
			shouldStrip:      false,
			expectDiagnostic: false,
		},
		{
			name:         "does not strip when capabilities holder says unknown",
			capabilities: NewVisionCapabilities(false),
			alias:        "test-model",
			messages: []provider.Message{{
				Role:    provider.MessageRoleUser,
				Content: "analyze",
				Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
			}},
			shouldStrip:      false,
			expectDiagnostic: false,
		},
		{
			name:         "falls back to old behavior when holder is nil and vision is false",
			capabilities: nil,
			alias:        "test-model",
			messages: []provider.Message{{
				Role:    provider.MessageRoleUser,
				Content: "analyze",
				Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
			}},
			shouldStrip:      true,
			expectDiagnostic: true,
		},
		{
			name:         "does not strip when holder is nil and vision is true",
			capabilities: nil,
			alias:        "test-model",
			messages: []provider.Message{{
				Role:    provider.MessageRoleUser,
				Content: "analyze",
				Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
			}},
			shouldStrip:      false,
			expectDiagnostic: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var events []output.Event
			var visionPtr *bool
			switch tc.name {
			case "falls back to old behavior when holder is nil and vision is false":
				visionFalse := false
				visionPtr = &visionFalse
			case "does not strip when holder is nil and vision is true":
				visionTrue := true
				visionPtr = &visionTrue
			}

			result, _ := stripImagesIfVisionDisabled(visionPtr, tc.messages, tc.alias, 1, output.SinkFunc(func(event output.Event) { events = append(events, event) }), tc.capabilities)

			// Check if images were stripped
			hasImages := false
			for _, msg := range result {
				if len(msg.Images) > 0 {
					hasImages = true
					break
				}
			}
			if hasImages == tc.shouldStrip {
				t.Errorf("images stripped = %v, want %v", !hasImages, tc.shouldStrip)
			}

			// Check for diagnostic event
			hasDiagnostic := false
			for _, event := range events {
				if payload, ok := event.Payload.(output.ProviderDiagnosticEvent); ok && payload.Kind == "vision_disabled" {
					hasDiagnostic = true
				}
			}
			if hasDiagnostic != tc.expectDiagnostic {
				t.Errorf("has diagnostic = %v, want %v", hasDiagnostic, tc.expectDiagnostic)
			}
		})
	}
}

func TestCompleteModelCallLatchesIncapableOnFirstVisionError(t *testing.T) {
	// Provider that fails with 400 on any call with images,
	// succeeds on calls without images
	prov := &fakeProvider{
		chatFn: func(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
			// Return 400 if request has images
			if len(req.Messages) > 0 && len(req.Messages[0].Images) > 0 {
				return provider.ChatResponse{}, &provider.HTTPError{
					StatusCode: 400,
					Status:     "400 Bad Request",
					Body:       "unknown variant image_url",
				}
			}
			// Success if no images
			return provider.ChatResponse{
				Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "ok"},
			}, nil
		},
		streamFn: func(_ context.Context, _ provider.ChatRequest) (<-chan provider.ChatChunk, error) {
			// Return error to force fallback to ChatCompletion
			return nil, errors.New("streaming not used")
		},
	}

	capabilities := NewVisionCapabilities(false)
	var events []output.Event

	// First call should fail with vision sentinel error and latch the model as incapable
	_, _, err := completeModelCall(context.Background(), RunRequest{
		Provider: prov,
		ResolvedModel: provider.ResolvedModel{
			Alias:  "test-model",
			Vision: ptrBool(true),
		},
		VisionCapabilities: capabilities,
		Events:             output.SinkFunc(func(event output.Event) { events = append(events, event) }),
	}, 1, provider.ChatRequest{
		Model: "test-model",
		Messages: []provider.Message{{
			Role:    provider.MessageRoleUser,
			Content: "analyze",
			Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
		}},
	}, nil, prompt.ModelTokenBudget{}, nil)

	if !errors.Is(err, errRetryTurnForVision) {
		t.Fatalf("completeModelCall() error = %v, want errRetryTurnForVision", err)
	}

	// Verify model was latched as incapable
	if state := capabilities.Get("test-model"); state != VisionIncapable {
		t.Errorf("capabilities.Get() = %v, want VisionIncapable", state)
	}

	// Verify discovery notification was emitted
	var sawDiscovery bool
	for _, event := range events {
		if payload, ok := event.Payload.(output.ProviderDiagnosticEvent); ok && payload.Kind == "vision_discovery" {
			sawDiscovery = true
		}
	}
	if !sawDiscovery {
		t.Fatal("expected vision_discovery diagnostic event")
	}
}

// TestCompleteModelCallImageRejectionGating pins that only image-related HTTP
// 400 bodies may trigger the image-free retry / vision latch. A generic 400
// (context length, stream-required) must surface unchanged and leave vision
// capability untouched, at both VisionUnknown and VisionCapable.
func TestCompleteModelCallImageRejectionGating(t *testing.T) {
	tests := []struct {
		name           string
		body           string
		initial        VisionState
		wantImageError bool
	}{
		{name: "context length 400 unknown vision", body: "maximum context length exceeded", initial: VisionUnknown},
		{name: "context length 400 capable vision", body: "maximum context length exceeded", initial: VisionCapable},
		{name: "stream required 400 unknown vision", body: "Stream must be set to true", initial: VisionUnknown},
		{name: "stream required 400 capable vision", body: "Stream must be set to true", initial: VisionCapable},
		{name: "image unsupported 400 unknown vision", body: "This model does not support image inputs", initial: VisionUnknown, wantImageError: true},
		{name: "image unsupported 400 capable vision", body: "This model does not support image inputs", initial: VisionCapable, wantImageError: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prov := &fakeProvider{
				chatFn: func(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
					if requestHasImages(req.Messages) {
						return provider.ChatResponse{}, &provider.HTTPError{StatusCode: 400, Status: "400 Bad Request", Body: tc.body}
					}
					return provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "ok"}}, nil
				},
			}
			capabilities := NewVisionCapabilities(false)
			if tc.initial != VisionUnknown {
				capabilities.SetDerived("test-model", tc.initial)
			}
			_, _, err := completeModelCall(context.Background(), RunRequest{
				Provider:           prov,
				ResolvedModel:      provider.ResolvedModel{Alias: "test-model"},
				VisionCapabilities: capabilities,
				Events:             output.NoopSink{},
			}, 1, provider.ChatRequest{
				Model: "test-model",
				Messages: []provider.Message{{
					Role:    provider.MessageRoleUser,
					Content: "analyze",
					Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
				}},
			}, nil, prompt.ModelTokenBudget{}, nil)

			if tc.wantImageError {
				if !errors.Is(err, errRetryTurnForVision) {
					t.Fatalf("completeModelCall() error = %v, want errRetryTurnForVision", err)
				}
				if state := capabilities.Get("test-model"); state != VisionIncapable {
					t.Errorf("vision state = %v, want VisionIncapable", state)
				}
				return
			}

			var httpErr *provider.HTTPError
			if !errors.As(err, &httpErr) {
				t.Fatalf("completeModelCall() error = %v, want the surfaced *provider.HTTPError", err)
			}
			if httpErr.StatusCode != 400 {
				t.Errorf("HTTPError.StatusCode = %d, want 400", httpErr.StatusCode)
			}
			if state := capabilities.Get("test-model"); state != tc.initial {
				t.Errorf("vision state = %v, want unchanged %v", state, tc.initial)
			}
			for i, req := range prov.requests {
				if !requestHasImages(req.Messages) {
					t.Errorf("request %d was issued without images despite a non-image 400", i)
				}
			}
		})
	}
}

// TestIsImageRejection covers the lowercase-substring marker matching used to
// gate the image-free retry on HTTP 400 bodies.
func TestIsImageRejection(t *testing.T) {
	tests := []struct {
		name string
		body string
		want bool
	}{
		{name: "empty body is not an image rejection", body: "", want: false},
		{name: "image marker", body: "This model does not support image inputs", want: true},
		{name: "vision marker", body: "vision is not enabled for this model", want: true},
		{name: "multimodal marker", body: "multimodal not supported", want: true},
		{name: "multi-modal marker", body: "multi-modal requests are rejected", want: true},
		{name: "marker match is case insensitive", body: "IMAGE INPUT NOT SUPPORTED", want: true},
		{name: "context length is not an image rejection", body: "maximum context length exceeded", want: false},
		{name: "stream required is not an image rejection", body: "Stream must be set to true", want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := isImageRejection(tc.body); got != tc.want {
				t.Errorf("isImageRejection(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

func visionCapWithIncapable(alias string) *VisionCapabilities {
	cap := NewVisionCapabilities(false)
	cap.LatchIncapable(alias)
	return cap
}

func visionCapWithCapable(alias string) *VisionCapabilities {
	cap := NewVisionCapabilities(false)
	cap.SetDerived(alias, VisionCapable)
	return cap
}

type countingTokenCounter struct {
	estimate provider.TokenEstimate
	err      error
	calls    int
	requests []provider.ChatRequest
}

func (c *countingTokenCounter) EstimateChatRequestTokens(_ context.Context, request provider.ChatRequest) (provider.TokenEstimate, error) {
	c.calls++
	c.requests = append(c.requests, request)
	return c.estimate, c.err
}

func (c *countingTokenCounter) ObserveUsage(context.Context, provider.ChatRequest, *provider.UsageStats) {
}

// trackingTokenCounter delegates to a real counter and records the estimate
// calls and observed requests, so tests can prove one estimate per model call.
type trackingTokenCounter struct {
	provider.TokenCounter
	estimateCalls int
	observed      []provider.ChatRequest
}

func (c *trackingTokenCounter) EstimateChatRequestTokens(ctx context.Context, request provider.ChatRequest) (provider.TokenEstimate, error) {
	c.estimateCalls++
	return c.TokenCounter.EstimateChatRequestTokens(ctx, request)
}

func (c *trackingTokenCounter) ObserveUsage(ctx context.Context, request provider.ChatRequest, usage *provider.UsageStats) {
	c.observed = append(c.observed, request)
	c.TokenCounter.ObserveUsage(ctx, request, usage)
}

func TestExecuteChatRequestUsesFitPromptEstimate(t *testing.T) {
	tests := []struct {
		name         string
		budget       prompt.ModelTokenBudget
		isCompaction bool
		estimate     provider.TokenEstimate
		wantKind     string
	}{
		{
			name:     "budgeted regular request reuses zero estimate",
			budget:   prompt.ModelTokenBudget{ContextSize: 4096, MaxCompletionTokens: 128},
			estimate: provider.TokenEstimate{Tokens: 0, RawTokens: 0},
			wantKind: "",
		},
		{
			name:         "budgeted compaction request reuses fit estimate",
			budget:       prompt.ModelTokenBudget{ContextSize: 4096, SummaryMaxTokens: 128},
			isCompaction: true,
			estimate:     provider.TokenEstimate{Tokens: 123, RawTokens: 456},
			wantKind:     output.APIRequestKindCompaction,
		},
		{
			name:     "request without context budget estimates directly",
			budget:   prompt.ModelTokenBudget{},
			estimate: provider.TokenEstimate{Tokens: 321, RawTokens: 654},
			wantKind: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			counter := &countingTokenCounter{estimate: tc.estimate}
			restore := provider.SwapDefaultTokenCounter(counter)
			defer restore()

			maxTokens := 64
			request := provider.ChatRequest{
				Model:     "test-model",
				Messages:  []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
				Tools:     []provider.ToolSpec{{Type: "function", Function: provider.ToolFunctionSpec{Name: "test"}}},
				MaxTokens: &maxTokens,
			}
			var events []output.Event
			var sent provider.ChatRequest
			prov := &fakeProvider{
				chatFn: func(_ context.Context, request provider.ChatRequest) (provider.ChatResponse, error) {
					sent = request
					return provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "ok"}}, nil
				},
			}

			_, _, err := executeChatRequestWithOptions(context.Background(), prov, 1, request, tc.budget, output.SinkFunc(func(event output.Event) {
				events = append(events, event)
			}), nil, tc.isCompaction, false, nil, chatExecOptions{}, nil)
			if err != nil {
				t.Fatalf("executeChatRequestWithOptions() error = %v", err)
			}
			if counter.calls != 1 {
				t.Fatalf("token estimate calls = %d, want 1", counter.calls)
			}
			if len(counter.requests) != 1 || !reflect.DeepEqual(counter.requests[0], request) {
				t.Fatalf("fit request = %+v, want unchanged request %+v", counter.requests, request)
			}
			if sent.RawPromptTokenEstimate != tc.estimate.RawTokens {
				t.Errorf("sent raw prompt token estimate = %d, want fit raw estimate %d", sent.RawPromptTokenEstimate, tc.estimate.RawTokens)
			}

			var event output.APIRequestEvent
			for _, candidate := range events {
				if payload, ok := candidate.Payload.(output.APIRequestEvent); ok {
					event = payload
					break
				}
			}
			if event.Model == "" {
				t.Fatal("expected APIRequestEvent")
			}
			if event.Kind != tc.wantKind {
				t.Fatalf("API request Kind = %q, want %q", event.Kind, tc.wantKind)
			}
			if event.EstimatedPromptTokens != tc.estimate.Tokens {
				t.Errorf("estimated prompt tokens = %d, want %d", event.EstimatedPromptTokens, tc.estimate.Tokens)
			}
			if event.RawPromptTokens != tc.estimate.RawTokens {
				t.Errorf("raw prompt tokens = %d, want %d", event.RawPromptTokens, tc.estimate.RawTokens)
			}
			if !reflect.DeepEqual(event.Messages, request.Messages) {
				t.Errorf("event messages = %+v, want unchanged request messages %+v", event.Messages, request.Messages)
			}
			if !reflect.DeepEqual(event.Tools, request.Tools) {
				t.Errorf("event tools = %+v, want unchanged request tools %+v", event.Tools, request.Tools)
			}
			if event.MaxTokens == nil || *event.MaxTokens != *request.MaxTokens {
				t.Errorf("event max tokens = %v, want %v", event.MaxTokens, request.MaxTokens)
			}
		})
	}
}

func TestExecuteChatRequestMarksCompactionRequest(t *testing.T) {
	prov := &fakeProvider{
		chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
			return provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "summary"}}, nil
		},
	}
	var events []output.Event
	budget := prompt.ModelTokenBudget{ContextSize: 4096, MaxCompletionTokens: 128}
	_, _, err := executeChatRequestWithOptions(context.Background(), prov, 1, provider.ChatRequest{Model: "test"}, budget, output.SinkFunc(func(event output.Event) {
		events = append(events, event)
	}), nil, true, false, nil, chatExecOptions{}, nil)
	if err != nil {
		t.Fatalf("executeChatRequestWithOptions() error = %v", err)
	}
	for _, event := range events {
		if payload, ok := event.Payload.(output.APIRequestEvent); ok {
			if payload.Kind != output.APIRequestKindCompaction {
				t.Fatalf("API request Kind = %q, want %q", payload.Kind, output.APIRequestKindCompaction)
			}
			return
		}
	}
	t.Fatal("expected APIRequestEvent")
}

func TestExecuteChatRequestCapturesPromptEstimate(t *testing.T) {
	tracker := &trackingTokenCounter{TokenCounter: provider.NewTokenCounter()}
	restore := provider.SwapDefaultTokenCounter(tracker)
	defer restore()

	request := provider.ChatRequest{
		Model:    "gpt-4o",
		Messages: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
	}
	beforeEstimate, err := provider.EstimateChatRequestTokenEstimate(context.Background(), request)
	if err != nil {
		t.Fatalf("EstimateChatRequestTokenEstimate() before call error = %v", err)
	}
	beforeCall := beforeEstimate.Tokens
	if beforeCall <= 0 || beforeEstimate.RawTokens <= 0 {
		t.Fatalf("pre-call estimate = %d, want positive estimate", beforeCall)
	}
	tracker.estimateCalls = 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d}}`, beforeCall*2)
	}))
	defer server.Close()
	prov, err := provider.NewOpenAICompat(provider.ClientConfig{BaseURL: server.URL, Model: request.Model})
	if err != nil {
		t.Fatalf("NewOpenAICompat() error = %v", err)
	}

	var event output.APIRequestEvent
	_, _, err = executeChatRequestWithOptions(context.Background(), prov, 1, request, prompt.ModelTokenBudget{}, output.SinkFunc(func(e output.Event) {
		if payload, ok := e.Payload.(output.APIRequestEvent); ok {
			event = payload
		}
	}), nil, false, false, nil, chatExecOptions{}, nil)
	if err != nil {
		t.Fatalf("executeChatRequestWithOptions() error = %v", err)
	}
	if tracker.estimateCalls != 1 {
		t.Fatalf("token estimate calls = %d, want 1 per model call", tracker.estimateCalls)
	}
	if len(tracker.observed) != 1 {
		t.Fatalf("observed usage requests = %d, want 1", len(tracker.observed))
	}
	if got := tracker.observed[0].RawPromptTokenEstimate; got != beforeEstimate.RawTokens {
		t.Fatalf("observed request raw estimate = %d, want pre-send raw estimate %d", got, beforeEstimate.RawTokens)
	}

	afterResponse, err := provider.EstimateChatRequestTokens(context.Background(), request)
	if err != nil {
		t.Fatalf("EstimateChatRequestTokens() after response error = %v", err)
	}
	if afterResponse == beforeCall {
		t.Fatalf("post-response estimate = %d, want calibration to change estimate from %d", afterResponse, beforeCall)
	}
	if event.EstimatedPromptTokens != beforeCall {
		t.Fatalf("estimated prompt tokens = %d, want pre-call estimate %d", event.EstimatedPromptTokens, beforeCall)
	}
	if event.RawPromptTokens != beforeEstimate.RawTokens {
		t.Fatalf("raw prompt tokens = %d, want pre-call raw estimate %d", event.RawPromptTokens, beforeEstimate.RawTokens)
	}
	if event.EstimatedPromptTokens == afterResponse {
		t.Fatalf("estimated prompt tokens = %d, want not post-response calibrated estimate %d", event.EstimatedPromptTokens, afterResponse)
	}
}

// TestEmitResponseWarningsReportsProviderDiagnostics proves a non-streaming call
// surfaces the provider warnings it folded instead of dropping them.
func TestEmitResponseWarningsReportsProviderDiagnostics(t *testing.T) {
	var events []output.Event
	sink := output.SinkFunc(func(event output.Event) { events = append(events, event) })
	emitResponseWarnings(sink, 3, provider.ChatResponse{Warnings: []string{"provider replaced its process"}})
	if len(events) != 1 {
		t.Fatalf("event count = %d, want one provider diagnostic", len(events))
	}
	payload, ok := events[0].Payload.(output.ProviderDiagnosticEvent)
	if !ok {
		t.Fatalf("event payload type = %T, want ProviderDiagnosticEvent", events[0].Payload)
	}
	if payload.Severity != "warning" || payload.Message != "provider replaced its process" || payload.Turn != 3 {
		t.Errorf("diagnostic = %+v, want the folded warning on turn 3", payload)
	}
}

// TestFitChatRequestEstimatorFailureFallsBackToZeroTokens pins the intentional
// fallback: when there is no context window to fit against, an estimator
// failure returns zero token counts and no error so the call still proceeds.
func TestFitChatRequestEstimatorFailureFallsBackToZeroTokens(t *testing.T) {
	estimateErr := errors.New("estimator unavailable")
	counter := &countingTokenCounter{err: estimateErr}
	restore := provider.SwapDefaultTokenCounter(counter)
	defer restore()

	request := provider.ChatRequest{
		Model:    "test-model",
		Messages: []provider.Message{{Role: provider.MessageRoleUser, Content: "hello"}},
	}
	fit, estimated, raw, err := fitChatRequest(context.Background(), request, prompt.ModelTokenBudget{}, false, chatExecOptions{})
	if err != nil {
		t.Fatalf("fitChatRequest() error = %v, want nil fallback for estimator failure %v", err, estimateErr)
	}
	if counter.calls != 1 {
		t.Fatalf("token estimate calls = %d, want 1", counter.calls)
	}
	if estimated != 0 || raw != 0 {
		t.Errorf("token counts = (%d, %d), want (0, 0)", estimated, raw)
	}
	if fit != (prompt.RequestTokenBudget{}) {
		t.Errorf("fit = %+v, want zero RequestTokenBudget", fit)
	}
}
