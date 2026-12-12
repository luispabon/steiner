package mcp

import (
	"context"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/sandbox"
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
	var gotExtra []string
	filterWrap := func(c *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
		gotExtra = extraEnv
		filtered := make([]string, 0, len(c.Env)+len(extraEnv))
		for _, kv := range c.Env {
			key, _, ok := strings.Cut(kv, "=")
			if ok && allowed[key] {
				filtered = append(filtered, kv)
			}
		}
		// The wrapper places the server's declared env itself, after its own
		// allowlist filtering, the way sandbox.WrapCommandModeEnv does.
		filtered = append(filtered, extraEnv...)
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

	if want := []string{"MCP_TOKEN=secret"}; !slices.Equal(gotExtra, want) {
		t.Errorf("wrap extraEnv = %v, want %v", gotExtra, want)
	}
	applied := 0
	for _, kv := range got.Env {
		if kv == "MCP_TOKEN=secret" {
			applied++
		}
	}
	if applied != 1 {
		t.Errorf("expected spec.Env to survive the filtering wrap exactly once, got %v", got.Env)
	}
	if last := got.Env[len(got.Env)-1]; last != "MCP_TOKEN=secret" {
		t.Errorf("server env is not last: got %v", got.Env)
	}
	for _, kv := range got.Env {
		key, _, _ := strings.Cut(kv, "=")
		if key != "MCP_TOKEN" && !allowed[key] {
			t.Errorf("expected non-allowlisted, non-spec.Env var to be filtered out, found %q in %v", kv, got.Env)
		}
	}
}

// TestBuildCommand_WrapOwnsServerEnv pins the env contract with a wrapper: the
// sorted pairs arrive as the explicit extraEnv argument, and the Env of the
// returned command is authoritative. A wrapper that leaves them out of Env
// drops them, so buildCommand must never apply them a second time.
func TestBuildCommand_WrapOwnsServerEnv(t *testing.T) {
	var gotExtra []string
	wrap := func(_ *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
		gotExtra = extraEnv
		return &exec.Cmd{
			Path: "/wrapped/bin",
			Args: []string{"/wrapped/bin"},
			Env:  []string{"FILTERED=1"},
		}, nil
	}

	spec := ServerSpec{
		Command: "/bin/true",
		Env:     map[string]string{"ZETA": "1", "ALPHA": "2", "MCP_TOKEN": "secret"},
	}

	got := mustBuildCommand(context.Background(), t, spec, wrap, io.Discard)

	wantExtra := []string{"ALPHA=2", "MCP_TOKEN=secret", "ZETA=1"}
	if !slices.Equal(gotExtra, wantExtra) {
		t.Errorf("wrap extraEnv = %v, want %v", gotExtra, wantExtra)
	}
	if want := []string{"FILTERED=1"}; !slices.Equal(got.Env, want) {
		t.Errorf("Env = %v, want the wrapped command's env verbatim %v", got.Env, want)
	}
}

// TestBuildCommand_WrapEnvServerValuesLast pins the ordering a
// Linux-compatible wrapper produces: the wrapper's own (filtered) env first,
// then the server's pairs, so a duplicate key resolves to the server's value.
func TestBuildCommand_WrapEnvServerValuesLast(t *testing.T) {
	wrap := func(c *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
		env := []string{"PATH=/filtered", "HOME=/sandbox"}
		env = append(env, extraEnv...)
		return &exec.Cmd{
			Path: "/usr/bin/bwrap",
			Args: []string{"/usr/bin/bwrap", "--", c.Path},
			Env:  env,
		}, nil
	}

	spec := ServerSpec{
		Command: "/bin/true",
		Env:     map[string]string{"PATH": "/server/bin", "TOKEN": "secret"},
	}

	got := mustBuildCommand(context.Background(), t, spec, wrap, io.Discard)

	want := []string{"PATH=/filtered", "HOME=/sandbox", "PATH=/server/bin", "TOKEN=secret"}
	if !slices.Equal(got.Env, want) {
		t.Fatalf("Env = %v, want %v", got.Env, want)
	}
}

// TestBuildCommand_NoWrapAppendsServerEnv pins the unwrapped path: the server's
// pairs are appended to the inherited environment, once, in sorted key order.
func TestBuildCommand_NoWrapAppendsServerEnv(t *testing.T) {
	spec := ServerSpec{
		Command: "/bin/true",
		Env:     map[string]string{"ZETA": "1", "ALPHA": "2"},
	}

	got := mustBuildCommand(context.Background(), t, spec, nil, io.Discard)

	inherited := os.Environ()
	if len(got.Env) != len(inherited)+2 {
		t.Fatalf("Env length = %d, want %d", len(got.Env), len(inherited)+2)
	}
	if !slices.Equal(got.Env[:len(inherited)], inherited) {
		t.Error("Env does not start with the inherited environment")
	}
	if want := []string{"ALPHA=2", "ZETA=1"}; !slices.Equal(got.Env[len(inherited):], want) {
		t.Errorf("Env tail = %v, want %v", got.Env[len(inherited):], want)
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

// TestBuildCommand_DisabledSandboxKeepsServerEnv pins the disabled-sandbox
// contract with the real wrapper: the server's configured pairs reach the child
// exactly once and, appended last, override an inherited variable of the same
// name.
func TestBuildCommand_DisabledSandboxKeepsServerEnv(t *testing.T) {
	t.Setenv("MCP_INHERITED", "host")
	root := t.TempDir()
	sb := sandbox.New(config.SandboxConfig{}, config.PermissionsConfig{}, root, root, root, root)
	wrap := func(c *exec.Cmd, extraEnv []string) (*exec.Cmd, error) {
		return sb.WrapCommandModeEnv(c, true, extraEnv)
	}

	spec := ServerSpec{
		Command: "/bin/true",
		Env:     map[string]string{"MCP_INHERITED": "server", "MCP_TOKEN": "secret"},
	}

	got := mustBuildCommand(context.Background(), t, spec, wrap, io.Discard)

	counts := map[string]int{}
	lastInherited := ""
	for _, kv := range got.Env {
		counts[kv]++
		if strings.HasPrefix(kv, "MCP_INHERITED=") {
			lastInherited = kv
		}
	}
	if counts["MCP_TOKEN=secret"] != 1 {
		t.Errorf("configured pair appears %d times, want exactly 1: %q", counts["MCP_TOKEN=secret"], got.Env)
	}
	if counts["MCP_INHERITED=server"] != 1 {
		t.Errorf("overriding pair appears %d times, want exactly 1: %q", counts["MCP_INHERITED=server"], got.Env)
	}
	if lastInherited != "MCP_INHERITED=server" {
		t.Errorf("last MCP_INHERITED entry = %q, want the configured value", lastInherited)
	}
	if !slices.Contains(got.Env, "MCP_INHERITED=host") {
		t.Errorf("inherited environment was not the base: %q", got.Env)
	}
	if want := []string{"MCP_INHERITED=server", "MCP_TOKEN=secret"}; !slices.Equal(got.Env[len(got.Env)-len(want):], want) {
		t.Errorf("configured pairs are not last: got %q, want %q", got.Env[len(got.Env)-len(want):], want)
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
