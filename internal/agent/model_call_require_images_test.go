package agent

import (
	"context"
	"errors"
	"testing"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

func requireImagesMessages() []provider.Message {
	return []provider.Message{{
		Role:    provider.MessageRoleUser,
		Content: "describe the image",
		Images:  []provider.ImageBlock{{MediaType: "image/png", Data: "abc"}},
	}}
}

func requireImagesRequest(prov provider.Provider, caps *VisionCapabilities) RunRequest {
	return RunRequest{
		Provider:           prov,
		ResolvedModel:      provider.ResolvedModel{Alias: "test-model"},
		VisionCapabilities: caps,
		RequireImages:      true,
		StreamingPreferred: true,
	}
}

func diagnosticKinds(events []output.Event) map[string]int {
	kinds := make(map[string]int)
	for _, event := range events {
		payload, ok := event.Payload.(output.ProviderDiagnosticEvent)
		if !ok {
			continue
		}
		kinds[payload.Kind]++
	}
	return kinds
}

func TestCompleteModelCallRequireImagesRejectsIncapableBeforeCall(t *testing.T) {
	t.Parallel()
	caps := NewVisionCapabilities(false)
	caps.SetDerived("test-model", VisionIncapable)
	var events []output.Event
	prov := &fakeProvider{chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
		t.Fatal("provider called for a known vision-incapable model")
		return provider.ChatResponse{}, nil
	}}
	req := requireImagesRequest(prov, caps)
	req.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	_, _, err := completeModelCall(context.Background(), req, 1, provider.ChatRequest{
		Model:    "test-model",
		Messages: requireImagesMessages(),
	}, nil, prompt.ModelTokenBudget{}, nil)
	if !errors.Is(err, ErrImagesRequired) {
		t.Fatalf("error = %v, want ErrImagesRequired", err)
	}
	if len(prov.requests) != 0 {
		t.Fatalf("provider requests = %d, want 0", len(prov.requests))
	}
	if kinds := diagnosticKinds(events); kinds["vision_disabled"] != 0 || kinds["vision_fallback"] != 0 {
		t.Fatalf("diagnostics = %v, want no strip or fallback warning", kinds)
	}
}

func TestCompleteModelCallRequireImagesDoesNotRetryAfterImageRejection(t *testing.T) {
	t.Parallel()
	caps := NewVisionCapabilities(false)
	var events []output.Event
	prov := &fakeProvider{chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
		return provider.ChatResponse{}, &provider.HTTPError{StatusCode: 400, Status: "400 Bad Request", Body: "image input is not supported for this model"}
	}}
	req := requireImagesRequest(prov, caps)
	req.Events = output.SinkFunc(func(event output.Event) { events = append(events, event) })

	_, _, err := completeModelCall(context.Background(), req, 1, provider.ChatRequest{
		Model:    "test-model",
		Messages: requireImagesMessages(),
	}, nil, prompt.ModelTokenBudget{}, nil)
	if !errors.Is(err, ErrImagesRequired) {
		t.Fatalf("error = %v, want ErrImagesRequired", err)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider requests = %d, want 1 (no retry without images)", len(prov.requests))
	}
	if len(prov.requests[0].Messages[0].Images) != 1 {
		t.Fatal("first request did not carry the image")
	}
	if got := caps.Get("test-model"); got != VisionIncapable {
		t.Fatalf("capability after rejection = %v, want VisionIncapable", got)
	}
	if kinds := diagnosticKinds(events); kinds["vision_fallback"] != 0 {
		t.Fatalf("diagnostics = %v, want no fallback retry warning", kinds)
	}
}

func TestCompleteModelCallRequireImagesAllowsUnknownModelSuccess(t *testing.T) {
	t.Parallel()
	caps := NewVisionCapabilities(false)
	prov := &fakeProvider{chatFn: func(_ context.Context, req provider.ChatRequest) (provider.ChatResponse, error) {
		if len(req.Messages[0].Images) != 1 {
			t.Fatal("request did not carry the image")
		}
		return provider.ChatResponse{Message: provider.Message{Role: provider.MessageRoleAssistant, Content: "described"}}, nil
	}}
	req := requireImagesRequest(prov, caps)

	_, _, err := completeModelCall(context.Background(), req, 1, provider.ChatRequest{
		Model:    "test-model",
		Messages: requireImagesMessages(),
	}, nil, prompt.ModelTokenBudget{}, nil)
	if err != nil {
		t.Fatalf("completeModelCall() error = %v", err)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(prov.requests))
	}
}

func TestCompleteModelCallRequireImagesDoesNotWrapGeneric400(t *testing.T) {
	t.Parallel()
	caps := NewVisionCapabilities(false)
	prov := &fakeProvider{chatFn: func(context.Context, provider.ChatRequest) (provider.ChatResponse, error) {
		return provider.ChatResponse{}, &provider.HTTPError{StatusCode: 400, Status: "400 Bad Request", Body: "context length exceeded"}
	}}
	req := requireImagesRequest(prov, caps)

	_, _, err := completeModelCall(context.Background(), req, 1, provider.ChatRequest{
		Model:    "test-model",
		Messages: requireImagesMessages(),
	}, nil, prompt.ModelTokenBudget{}, nil)
	if err == nil {
		t.Fatal("expected generic 400 error")
	}
	if errors.Is(err, ErrImagesRequired) {
		t.Fatalf("generic 400 wrapped as image requirement: %v", err)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider requests = %d, want 1", len(prov.requests))
	}
	if got := caps.Get("test-model"); got != VisionUnknown {
		t.Fatalf("capability after generic 400 = %v, want VisionUnknown", got)
	}
}
