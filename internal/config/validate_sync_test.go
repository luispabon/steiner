package config_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

func TestLoadAcceptsCanonicalSubAgentTypes(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.yaml")

	var subAgents strings.Builder
	for _, agentType := range delegation.AllAgentTypes() {
		fmt.Fprintf(&subAgents, "        %s: default\n", agentType)
	}
	writeValidationSyncConfig(t, configPath, fmt.Sprintf("providers:\n  local:\n    type: openai_compat\n    base_url: http://localhost:11434/v1\nmodels:\n  definitions:\n    default:\n      provider: local\n      id: base\n  profiles:\n    default:\n      default_model: default\n      sub_agents:\n%s", subAgents.String()))

	if _, err := config.Load(config.LoadOptions{
		HomeDir:      filepath.Join(tempDir, "home"),
		WorkingDir:   tempDir,
		Env:          map[string]string{},
		CLI:          config.CLIOverrides{ConfigPath: configPath},
		ProjectTrust: config.ProjectTrustTrusted,
	}); err != nil {
		t.Fatalf("config.Load() error = %v, want nil", err)
	}
}

func TestLoadRejectsUnknownSubAgentType(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.yaml")
	writeValidationSyncConfig(t, configPath, "models:\n  profiles:\n    default:\n      default_model: default\n      sub_agents:\n        bogus: default\n")

	_, err := config.Load(config.LoadOptions{
		HomeDir:      filepath.Join(tempDir, "home"),
		WorkingDir:   tempDir,
		Env:          map[string]string{},
		CLI:          config.CLIOverrides{ConfigPath: configPath},
		ProjectTrust: config.ProjectTrustTrusted,
	})
	if err == nil {
		t.Fatal("config.Load() error = nil, want unknown sub-agent type error")
	}
	if !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("config.Load() error = %v, want error containing bogus", err)
	}
}

func TestLoadAcceptsDerivedOneShotPhases(t *testing.T) {
	for _, phase := range []oneshot.Phase{oneshot.PhasePlan, oneshot.PhaseImplement, oneshot.PhaseReview} {
		t.Run(string(phase), func(t *testing.T) {
			if err := loadProfileAssignmentConfig(t, "oneshot", string(phase)); err != nil {
				t.Fatalf("config.Load() error = %v, want nil", err)
			}
		})
	}
}

func TestLoadRejectsHandoffDestinationAsOneShotPhase(t *testing.T) {
	err := loadProfileAssignmentConfig(t, "oneshot", "build")
	if err == nil {
		t.Fatal("config.Load() error = nil, want unknown oneshot phase error")
	}
	if !strings.Contains(err.Error(), `models.profiles["default"].oneshot contains unknown phase "build"`) {
		t.Fatalf("config.Load() error = %v, want unknown oneshot phase error", err)
	}
}

func TestLoadAcceptsDerivedWorkflowHandoffDestinations(t *testing.T) {
	for _, destination := range workflowHandoffDestinations(t) {
		t.Run(destination, func(t *testing.T) {
			if err := loadProfileAssignmentConfig(t, "workflow_handoff", destination); err != nil {
				t.Fatalf("config.Load() error = %v, want nil", err)
			}
		})
	}
}

func TestLoadRejectsOneShotPhaseAsWorkflowHandoffDestination(t *testing.T) {
	err := loadProfileAssignmentConfig(t, "workflow_handoff", "plan")
	if err == nil {
		t.Fatal("config.Load() error = nil, want unknown workflow_handoff destination error")
	}
	if !strings.Contains(err.Error(), `models.profiles["default"].workflow_handoff contains unknown destination "plan"`) {
		t.Fatalf("config.Load() error = %v, want unknown workflow_handoff destination error", err)
	}
}

func workflowHandoffDestinations(t *testing.T) []string {
	t.Helper()
	properties, ok := builtin.WorkflowHandoffSchema()["properties"].(map[string]any)
	if !ok {
		t.Fatal("workflow_handoff schema properties are not an object")
	}
	next, ok := properties["next"].(map[string]any)
	if !ok {
		t.Fatal("workflow_handoff next schema is not an object")
	}
	destinations, ok := next["enum"].([]string)
	if !ok {
		t.Fatal("workflow_handoff next enum is not a string slice")
	}
	if len(destinations) == 0 {
		t.Fatal("workflow_handoff next enum is empty")
	}
	return destinations
}

func loadProfileAssignmentConfig(t *testing.T, field, key string) error {
	t.Helper()
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.yaml")
	writeValidationSyncConfig(t, configPath, fmt.Sprintf(`providers:
  local:
    type: openai_compat
    base_url: http://localhost:11434/v1
models:
  definitions:
    default:
      provider: local
      id: base
  profiles:
    default:
      default_model: default
      %s:
        %s: default
`, field, key))
	_, err := config.Load(config.LoadOptions{
		HomeDir:      filepath.Join(tempDir, "home"),
		WorkingDir:   tempDir,
		Env:          map[string]string{},
		CLI:          config.CLIOverrides{ConfigPath: configPath},
		ProjectTrust: config.ProjectTrustTrusted,
	})
	return err
}

func writeValidationSyncConfig(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatalf("write config fixture: %v", err)
	}
}
