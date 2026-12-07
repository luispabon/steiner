package interactive

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
)

func TestSwitchModelUpdatesEffectiveAssignmentsCallback(t *testing.T) {
	var got []config.EffectiveModelAssignments
	s := testNewSession(t, Dependencies{
		OnEffectiveAssignmentsChanged: func(effective config.EffectiveModelAssignments) {
			got = append(got, effective)
		},
		Config: config.Config{
			Providers: map[string]config.ProviderConfig{"local": {Type: config.ProviderTypeOpenAICompat, BaseURL: "http://example/v1"}},
			Models: config.ModelsConfig{
				Effective: config.EffectiveModelAssignments{DefaultModel: "default", ActiveOrchestratorModel: "default"},
				Definitions: map[string]config.ModelConfig{
					"default": {Provider: "local", ID: "default-id"},
					"other":   {Provider: "local", ID: "other-id"},
				},
			},
		},
	})
	if err := s.Handle(context.Background(), SwitchModel{Name: "other"}); err != nil {
		t.Fatalf("Handle(SwitchModel) error = %v", err)
	}
	if len(got) != 1 || got[0].ActiveOrchestratorModel != "other" {
		t.Fatalf("callback assignments = %+v, want one update to other", got)
	}
	if err := s.Handle(context.Background(), SwitchModel{Name: "missing"}); err == nil {
		t.Fatal("Handle(invalid SwitchModel) error = nil, want error")
	}
	if len(got) != 1 {
		t.Fatalf("callback count after failed switch = %d, want 1", len(got))
	}
}

func TestSwitchModelRecorderFailureWarnsAndSucceeds(t *testing.T) {
	t.Parallel()
	var events []output.Event
	s := testNewSession(t, Dependencies{
		BaseEvents: output.SinkFunc(func(event output.Event) {
			events = append(events, event)
		}),
		RecordModelSwitch: func(string, string) error {
			return errors.New("stats disk full")
		},
		Config: config.Config{
			Providers: map[string]config.ProviderConfig{"local": {Type: config.ProviderTypeOpenAICompat, BaseURL: "http://example/v1"}},
			Models: config.ModelsConfig{
				Effective: config.EffectiveModelAssignments{DefaultModel: "current", ActiveOrchestratorModel: "current"},
				Definitions: map[string]config.ModelConfig{
					"current": {Provider: "local", ID: "current-id"},
					"fast":    {Provider: "local", ID: "fast-id"},
				},
			},
		},
	})

	if err := s.Handle(context.Background(), SwitchModel{Name: "fast"}); err != nil {
		t.Fatalf("Handle(SwitchModel) = %v, want nil", err)
	}
	if got := s.deps.Config.Models.Effective.ActiveOrchestratorModel; got != "fast" {
		t.Fatalf("config active_orchestrator_model = %q, want %q", got, "fast")
	}

	var warnings []string
	for _, event := range events {
		if payload, ok := event.Payload.(output.ConfigWarningEvent); ok {
			warnings = append(warnings, payload.Message)
		}
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "stats disk full") {
		t.Fatalf("config warnings = %q, want one warning containing the recorder error", warnings)
	}
}
