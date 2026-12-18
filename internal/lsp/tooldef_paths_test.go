package lsp

import (
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestToolDefsPathProperties pins the LSP tool set and each tool's schema
// property names. Tool policy normalizes only the "file" argument for
// lsp_-prefixed tools without importing this package, so any new property or
// tool must be reviewed for path-bearing arguments.
func TestToolDefsPathProperties(t *testing.T) {
	t.Parallel()
	defs := ToolDefs(nil)

	wantProperties := map[string][]string{
		"lsp_definitions":      {"file", "line", "column", "symbol"},
		"lsp_references":       {"file", "line", "column", "symbol", "include_declaration"},
		"lsp_diagnostics":      {"file"},
		"lsp_hover":            {"file", "line", "column", "symbol"},
		"lsp_symbols":          {"query", "file"},
		"lsp_implementations":  {"file", "line", "column", "symbol"},
		"lsp_type_definitions": {"file", "line", "column", "symbol"},
	}

	gotNames := make([]string, 0, len(defs))
	for _, def := range defs {
		if !strings.HasPrefix(def.Name, "lsp_") {
			t.Errorf("tool %q lacks the lsp_ prefix required by policy normalization", def.Name)
		}
		gotNames = append(gotNames, def.Name)
	}
	sort.Strings(gotNames)

	wantNames := make([]string, 0, len(wantProperties))
	for name := range wantProperties {
		wantNames = append(wantNames, name)
	}
	sort.Strings(wantNames)
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("tool set = %v, want %v", gotNames, wantNames)
	}

	for _, def := range defs {
		props, ok := def.ParameterSchema["properties"].(map[string]any)
		if !ok {
			t.Errorf("tool %q: schema has no properties object", def.Name)
			continue
		}
		gotProps := make([]string, 0, len(props))
		for name := range props {
			gotProps = append(gotProps, name)
		}
		sort.Strings(gotProps)
		wantProps := slices.Clone(wantProperties[def.Name])
		sort.Strings(wantProps)
		if !slices.Equal(gotProps, wantProps) {
			t.Errorf("tool %q properties = %v, want %v; review policy-root normalization for new path-bearing arguments", def.Name, gotProps, wantProps)
		}
	}
}
