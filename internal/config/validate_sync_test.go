package config_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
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
	for _, phase := range oneshotPhaseNames(t) {
		t.Run(phase, func(t *testing.T) {
			if err := loadProfileAssignmentConfig(t, "oneshot", phase); err != nil {
				t.Fatalf("config.Load() error = %v, want nil", err)
			}
		})
	}
}

// oneshotPhaseNames parses the oneshot package source for its exported Phase
// constants, so a new phase cannot be added without the config accept path
// learning about it.
func oneshotPhaseNames(t *testing.T) []string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve test file path")
	}
	dir := filepath.Join(filepath.Dir(thisFile), "..", "oneshot")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read oneshot package source directory %s: %v", dir, err)
	}
	fset := token.NewFileSet()

	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse oneshot source %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			genDecl, ok := decl.(*ast.GenDecl)
			if !ok || genDecl.Tok != token.CONST {
				continue
			}
			for _, spec := range genDecl.Specs {
				valueSpec, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				ident, ok := valueSpec.Type.(*ast.Ident)
				if !ok || ident.Name != "Phase" {
					continue
				}
				for i, ident := range valueSpec.Names {
					if !ast.IsExported(ident.Name) {
						continue
					}
					if len(valueSpec.Values) != len(valueSpec.Names) {
						t.Fatalf("%s: exported Phase constant must declare its own string literal", ident.Name)
					}
					lit, ok := valueSpec.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						t.Fatalf("%s: Phase constant value is not a string literal", ident.Name)
					}
					value, err := strconv.Unquote(lit.Value)
					if err != nil {
						t.Fatalf("unquote Phase constant %s: %v", ident.Name, err)
					}
					names = append(names, value)
				}
			}
		}
	}
	if len(names) == 0 {
		t.Fatal("no exported Phase constants found in oneshot source")
	}
	sort.Strings(names)
	return names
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
