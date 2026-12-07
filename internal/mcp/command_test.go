package mcp

import (
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestBuildCommand_Basic(t *testing.T) {
	spec := ServerSpec{
		Name:    "fixture",
		Command: "/usr/bin/env",
		Args:    []string{"-i"},
		Env:     map[string]string{"FOO": "bar", "BAZ": "qux"},
	}
	stderr := io.Discard

	cmd := mustBuildCommand(context.Background(), t, spec, nil, stderr)

	if cmd.Path != spec.Command {
		t.Errorf("Path = %q, want %q", cmd.Path, spec.Command)
	}
	wantArgs := append([]string{spec.Command}, spec.Args...)
	if !slices.Equal(cmd.Args, wantArgs) {
		t.Errorf("Args = %v, want %v", cmd.Args, wantArgs)
	}
	if cmd.Stdin != nil {
		t.Error("Stdin must stay nil for the SDK's StdinPipe")
	}
	if cmd.Stdout != nil {
		t.Error("Stdout must stay nil for the SDK's StdoutPipe")
	}
	if cmd.Stderr != stderr {
		t.Error("Stderr not set to the provided writer")
	}
	for _, kv := range os.Environ() {
		if !slices.Contains(cmd.Env, kv) {
			t.Errorf("Env missing os.Environ() entry %q", kv)
		}
	}
	for k, v := range spec.Env {
		if !slices.Contains(cmd.Env, k+"="+v) {
			t.Errorf("Env missing spec entry %q", k+"="+v)
		}
	}
	if len(cmd.Env) != len(os.Environ())+len(spec.Env) {
		t.Errorf("Env length = %d, want %d", len(cmd.Env), len(os.Environ())+len(spec.Env))
	}
}

func TestBuildCommand_SpecEnvSurvivesFilteringWrap(t *testing.T) {
	allowed := map[string]bool{"PATH": true, "HOME": true}
	filterWrap := func(c *exec.Cmd) (*exec.Cmd, error) {
		filtered := make([]string, 0, len(c.Env))
		for _, kv := range c.Env {
			key, _, ok := strings.Cut(kv, "=")
			if ok && allowed[key] {
				filtered = append(filtered, kv)
			}
		}
		return &exec.Cmd{
			Path: "/wrapped/bin",
			Args: []string{"/wrapped/bin"},
			Env:  filtered,
		}, nil
	}

	spec := ServerSpec{
		Command: "/bin/true",
		Env:     map[string]string{"MCP_TOKEN": "secret"},
	}

	got := mustBuildCommand(context.Background(), t, spec, filterWrap, io.Discard)

	if !slices.Contains(got.Env, "MCP_TOKEN=secret") {
		t.Errorf("expected spec.Env to survive the filtering wrap, got %v", got.Env)
	}
	for _, kv := range got.Env {
		key, _, _ := strings.Cut(kv, "=")
		if key != "MCP_TOKEN" && !allowed[key] {
			t.Errorf("expected non-allowlisted, non-spec.Env var to be filtered out, found %q in %v", kv, got.Env)
		}
	}
}

func TestBuildCommand_SpecEnvOrderIsDeterministic(t *testing.T) {
	spec := ServerSpec{
		Command: "/bin/true",
		Env:     map[string]string{"ZETA": "1", "ALPHA": "2", "MID": "3"},
	}

	first := mustBuildCommand(context.Background(), t, spec, nil, io.Discard)
	second := mustBuildCommand(context.Background(), t, spec, nil, io.Discard)

	specTail := func(env []string) []string {
		return env[len(env)-3:]
	}
	firstTail := specTail(first.Env)
	secondTail := specTail(second.Env)

	if !slices.Equal(firstTail, secondTail) {
		t.Fatalf("spec.Env ordering not deterministic across calls: %v vs %v", firstTail, secondTail)
	}
	want := []string{"ALPHA=2", "MID=3", "ZETA=1"}
	if !slices.Equal(firstTail, want) {
		t.Fatalf("spec.Env not in sorted-key order: got %v, want %v", firstTail, want)
	}
}

func mustBuildCommand(ctx context.Context, t *testing.T, spec ServerSpec, wrap WrapFn, stderr io.Writer) *exec.Cmd {
	t.Helper()
	cmd, err := buildCommand(ctx, spec, wrap, stderr)
	if err != nil {
		t.Fatalf("buildCommand: %v", err)
	}
	return cmd
}
