package tool

import (
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestNewRegistryFromConfigCopiesDefinitions(t *testing.T) {
	cfg := config.Config{
		Tools: map[string]config.ToolConfig{
			"read": {
				Exec:        "/bin/read",
				Subcommand:  "file",
				Description: "Read a file",
				Parameters: map[string]any{
					"type": "object",
				},
				Timeout: config.MustDuration("5s"),
			},
		},
	}

	reg := NewRegistryFromConfig(cfg)
	def, ok := reg.Get("read")
	if !ok {
		t.Fatal("Get(read) = false, want true")
	}
	if def.Name != "read" {
		t.Fatalf("Name = %q, want read", def.Name)
	}
	if def.ExecPath != "/bin/read" {
		t.Fatalf("ExecPath = %q, want /bin/read", def.ExecPath)
	}
	if def.Subcommand != "file" {
		t.Fatalf("Subcommand = %q, want file", def.Subcommand)
	}
	if def.Description != "Read a file" {
		t.Fatalf("Description = %q, want Read a file", def.Description)
	}
	if def.Timeout != 5_000_000_000 {
		t.Fatalf("Timeout = %v, want 5s", def.Timeout)
	}
}

func TestRegistryToProviderSpecs(t *testing.T) {
	reg := NewRegistry(
		ToolDef{
			Name:        "mutate",
			Description: "Mutate files",
			ParameterSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"path": map[string]any{"type": "string"},
				},
			},
		},
		ToolDef{Name: "glob", Description: "Find files by pattern"},
		ToolDef{Name: "read", Description: "Read files"},
	)

	specs := reg.ToProviderSpecs()
	if got := len(specs); got != 3 {
		t.Fatalf("len(ToProviderSpecs) = %d, want 3", got)
	}

	want := []struct {
		name        string
		description string
	}{
		{name: "glob", description: "Find files by pattern"},
		{name: "mutate", description: "Mutate files"},
		{name: "read", description: "Read files"},
	}
	for i, w := range want {
		if got := specs[i].Type; got != "function" {
			t.Fatalf("specs[%d].Type = %q, want function", i, got)
		}
		if got := specs[i].Function.Name; got != w.name {
			t.Fatalf("specs[%d].Function.Name = %q, want %q", i, got, w.name)
		}
		if got := specs[i].Function.Description; got != w.description {
			t.Fatalf("specs[%d].Function.Description = %q, want %q", i, got, w.description)
		}
	}

	// Parameter maps are cloned, so mutating a returned spec cannot alter the
	// registry or a later snapshot.
	mutateParameters := specs[1].Function.Parameters
	mutateParameters["type"] = "mutated"
	properties, ok := mutateParameters["properties"].(map[string]any)
	if !ok {
		t.Fatalf("specs[1].Function.Parameters[properties] type = %T, want map[string]any", mutateParameters["properties"])
	}
	properties["injected"] = map[string]any{"type": "string"}

	again := reg.ToProviderSpecs()
	if got := again[1].Function.Parameters["type"]; got != "object" {
		t.Fatalf("second ToProviderSpecs parameters[type] = %#v, want object", got)
	}
	againProperties, ok := again[1].Function.Parameters["properties"].(map[string]any)
	if !ok {
		t.Fatalf("second ToProviderSpecs parameters[properties] type = %T, want map[string]any", again[1].Function.Parameters["properties"])
	}
	if _, exists := againProperties["injected"]; exists {
		t.Fatal("mutating a returned spec injected a parameter into a later snapshot")
	}

	var nilReg *Registry
	if got := nilReg.ToProviderSpecs(); got != nil {
		t.Fatalf("nil ToProviderSpecs() = %v, want nil", got)
	}
	if got := NewRegistry().ToProviderSpecs(); got != nil {
		t.Fatalf("empty ToProviderSpecs() = %v, want nil", got)
	}
}
