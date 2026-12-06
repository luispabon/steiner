package delegation

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

func visionBoolPtr(value bool) *bool { return &value }

// TestVisionHandlerRejectsKnownIncapableModel pins that a vision child is not
// started, and therefore no image is transmitted, when the resolved model is
// known to reject images. Unknown capability remains allowed for discovery.
func TestVisionHandlerRejectsKnownIncapableModel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		agentModels  map[string]string
		defaultModel string
		vision       *bool
		wantErr      bool
		wantAlias    string
	}{
		{
			name:         "explicit alias incapable",
			agentModels:  map[string]string{string(AgentTypeVision): "text-only"},
			defaultModel: "profile-default",
			vision:       visionBoolPtr(false),
			wantErr:      true,
			wantAlias:    "text-only",
		},
		{
			name:         "inherited default incapable",
			defaultModel: "text-only-default",
			vision:       visionBoolPtr(false),
			wantErr:      true,
			wantAlias:    "text-only-default",
		},
		{
			name:         "inherited default unknown",
			defaultModel: "unknown-default",
			wantAlias:    "unknown-default",
		},
		{
			name:         "explicit alias capable",
			agentModels:  map[string]string{string(AgentTypeVision): "image-model"},
			defaultModel: "profile-default",
			vision:       visionBoolPtr(true),
			wantAlias:    "image-model",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			imgPath := filepath.Join(dir, "test.png")
			if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
				t.Fatalf("write temp image: %v", err)
			}
			store := agent.NewImageStore(dir)
			ref := store.Register(imgPath, "image/png", 10, 20, 15)

			var resolvedAlias string
			runCount := 0
			deps := minimalDeps(&mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
				runCount++
				return successRunState(), nil
			}})
			deps.ImageStore = store
			deps.AgentModels = tt.agentModels
			deps.DefaultModel = tt.defaultModel
			deps.ModelResolver = func(alias string) (provider.Provider, provider.ResolvedModel, error) {
				resolvedAlias = alias
				return stubProvider{}, provider.ResolvedModel{Alias: alias, Vision: tt.vision}, nil
			}

			_, err := newVisionHandler(deps)(context.Background(), subAgentTaskWithImageID("describe", ref.ID))
			if resolvedAlias != tt.wantAlias {
				t.Fatalf("resolved alias = %q, want %q", resolvedAlias, tt.wantAlias)
			}
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected incapable model error")
				}
				if !tool.IsModelGuidance(err) {
					t.Fatal("incapable model error is not model guidance")
				}
				for _, want := range []string{"cannot view images", "sub_agents.vision", "default_model", tt.wantAlias} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("error = %q, want %q", err, want)
					}
				}
				if runCount != 0 {
					t.Fatalf("runner called %d times, want 0", runCount)
				}
				return
			}
			if err != nil {
				t.Fatalf("handler error = %v", err)
			}
			if runCount != 1 {
				t.Fatalf("runner called %d times, want 1", runCount)
			}
		})
	}
}

func TestVisionHandlerImageFailurePropagatesActionableResult(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	imgPath := filepath.Join(dir, "test.png")
	if err := os.WriteFile(imgPath, []byte("fake-png-content"), 0o600); err != nil {
		t.Fatalf("write temp image: %v", err)
	}
	store := agent.NewImageStore(dir)
	ref := store.Register(imgPath, "image/png", 10, 20, 15)

	var captured agent.RunRequest
	deps := minimalDeps(&mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		captured = req
		return agent.RunState{StopReason: agent.StopReasonError}, &agent.ReportedError{Err: agent.ErrImagesRequired}
	}})
	deps.ImageStore = store
	deps.DefaultModel = "unknown-vision-default"
	deps.ModelResolver = func(alias string) (provider.Provider, provider.ResolvedModel, error) {
		return stubProvider{}, provider.ResolvedModel{Alias: alias}, nil
	}

	raw, err := newVisionHandler(deps)(context.Background(), subAgentTaskWithImageID("describe", ref.ID))
	if err != nil {
		t.Fatalf("handler error = %v, want a failed delegation result", err)
	}
	if !captured.RequireImages {
		t.Fatal("vision child request did not set RequireImages")
	}
	execution, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("result type = %T, want tool.ExecutionResult", raw)
	}
	result, ok := execution.Value.(Result)
	if !ok {
		t.Fatalf("result value = %T, want delegation.Result", execution.Value)
	}
	if result.Status != StatusFailed {
		t.Fatalf("status = %q, want failed", result.Status)
	}
	if !strings.Contains(result.Reason, agent.ErrImagesRequired.Error()) {
		t.Fatalf("reason = %q, want ErrImagesRequired text", result.Reason)
	}
}
