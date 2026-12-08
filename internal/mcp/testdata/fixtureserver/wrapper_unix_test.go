//go:build !windows

package fixtureserver

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteWrapperUnix(t *testing.T) {
	dir := t.TempDir()
	path, env, err := WriteWrapper(dir, "fixtureserver", Env, "/tmp/mcp.test")
	if err != nil {
		t.Fatalf("WriteWrapper: %v", err)
	}
	wantPath := filepath.Join(dir, "fixtureserver")
	if path != wantPath {
		t.Errorf("path = %q, want %q", path, wantPath)
	}
	if env != nil {
		t.Errorf("env = %q, want nil", env)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat wrapper: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("mode = %o, want 755", info.Mode().Perm())
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read wrapper: %v", err)
	}
	script := string(data)
	for _, want := range []string{
		"#!/bin/sh\n",
		`GORACE="$GORACE atexit_sleep_ms=0" `,
		Env + "=1 exec '/tmp/mcp.test' \"$@\"\n",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script %q does not contain %q", script, want)
		}
	}
}

func TestWriteWrapperUnixExecsQuotedPath(t *testing.T) {
	dir := t.TempDir()
	targetDir := filepath.Join(dir, "it's a dir")
	if err := os.Mkdir(targetDir, 0o755); err != nil {
		t.Fatalf("create target dir: %v", err)
	}
	target := filepath.Join(targetDir, "target")
	script := "#!/bin/sh\nprintf '%s\\n' \"${STEINER_MCP_FIXTURE_SERVER:-unset}\" \"$@\"\n"
	if err := os.WriteFile(target, []byte(script), 0o755); err != nil {
		t.Fatalf("write target: %v", err)
	}

	path, env, err := WriteWrapper(dir, "fixtureserver", Env, target)
	if err != nil {
		t.Fatalf("WriteWrapper: %v", err)
	}
	cmd := exec.Command(path, "a b", "c")
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("run wrapper: %v", err)
	}
	want := "1\na b\nc\n"
	if string(out) != want {
		t.Errorf("output = %q, want %q", out, want)
	}
}

func TestWriteWrapperUnixErrors(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	path, env, err := WriteWrapper(dir, "fixtureserver", Env, "/tmp/mcp.test")
	if err == nil {
		t.Fatal("WriteWrapper into missing dir: want error, got nil")
	}
	if path != "" || env != nil {
		t.Errorf("path = %q, env = %q; want empty path and nil env", path, env)
	}
}

func TestWriteWrapperUnixOverwritesExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "fixtureserver")
	if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
		t.Fatalf("write stale wrapper: %v", err)
	}

	got, _, err := WriteWrapper(dir, "fixtureserver", Env, "/tmp/mcp.test")
	if err != nil {
		t.Fatalf("WriteWrapper: %v", err)
	}
	if got != path {
		t.Errorf("path = %q, want %q", got, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read wrapper: %v", err)
	}
	if !strings.HasPrefix(string(data), "#!/bin/sh\n") {
		t.Errorf("wrapper content = %q, want script starting with shebang", data)
	}
}
