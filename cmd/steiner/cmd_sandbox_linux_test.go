//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/sandbox"
)

// bwrapInvocationEnd marks the end of one recorded bwrap invocation.
const bwrapInvocationEnd = "--steiner-fake-bwrap-invocation-end--"

// writeFakeBwrap writes a bwrap stand-in into a temp dir and returns the dir.
// The stand-in records every invocation's arguments one per line, terminated by
// bwrapInvocationEnd, and, when breakLaunch is set, fails the production launch
// (the invocation carrying --chdir) while the generic probe still succeeds.
func writeFakeBwrap(t *testing.T, recordPath string, breakLaunch bool) string {
	t.Helper()
	dir := t.TempDir()
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	if recordPath != "" {
		script.WriteString("{\n")
		script.WriteString("  for arg in \"$@\"; do printf '%s\\n' \"$arg\"; done\n")
		script.WriteString("  printf '%s\\n' " + shellQuote(bwrapInvocationEnd) + "\n")
		script.WriteString("} >> " + shellQuote(recordPath) + "\n")
	}
	if breakLaunch {
		script.WriteString("for arg in \"$@\"; do\n")
		script.WriteString("  if [ \"$arg\" = \"--chdir\" ]; then\n")
		script.WriteString("    printf '%s\\n' 'bwrap: simulated configured launch failure' >&2\n")
		script.WriteString("    exit 1\n")
		script.WriteString("  fi\n")
		script.WriteString("done\n")
	}
	script.WriteString("exit 0\n")
	if err := os.WriteFile(filepath.Join(dir, "bwrap"), []byte(script.String()), 0o755); err != nil {
		t.Fatalf("write fake bwrap: %v", err)
	}
	return dir
}

// writeBlockingFakeBwrap writes a bwrap stand-in that records that it started
// and then becomes one predictable long-lived command through a direct exec, so
// the launch test cancels a started process without a grandchild or an inherited
// pipe.
func writeBlockingFakeBwrap(t *testing.T, markerPath string) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" +
		"printf 'started\\n' > " + shellQuote(markerPath) + "\n" +
		"exec sleep 30\n"
	if err := os.WriteFile(filepath.Join(dir, "bwrap"), []byte(script), 0o755); err != nil {
		t.Fatalf("write blocking fake bwrap: %v", err)
	}
	return dir
}

// waitForStartedMarker waits until the stand-in's marker exists.
func waitForStartedMarker(t *testing.T, markerPath string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(markerPath); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for the launch to start (%q)", markerPath)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// shellQuote single-quotes value for a POSIX shell.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// pathWithDir prepends dir to the current PATH.
func pathWithDir(dir string) string {
	return dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

// readBwrapInvocations returns the recorded bwrap invocations, or nil when the
// stand-in never ran.
func readBwrapInvocations(t *testing.T, recordPath string) [][]string {
	t.Helper()
	data, err := os.ReadFile(recordPath)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read fake bwrap record: %v", err)
	}
	var invocations [][]string
	var current []string
	for _, line := range strings.Split(string(data), "\n") {
		switch line {
		case "":
			continue
		case bwrapInvocationEnd:
			invocations = append(invocations, current)
			current = nil
		default:
			current = append(current, line)
		}
	}
	return invocations
}

// containsSequence reports whether args holds seq as consecutive entries.
func containsSequence(args, seq []string) bool {
	for i := 0; i+len(seq) <= len(args); i++ {
		if slices.Equal(args[i:i+len(seq)], seq) {
			return true
		}
	}
	return false
}

// newLaunchTestSandbox builds a Linux sandbox over a temp project root.
func newLaunchTestSandbox(t *testing.T, enabled bool) (string, *sandbox.Sandbox) {
	t.Helper()
	root := t.TempDir()
	return root, sandbox.New(config.SandboxConfig{Enabled: enabled}, config.PermissionsConfig{}, root, root, "", "")
}

func TestLaunchSandboxCheckRunsThroughConfiguredSandbox(t *testing.T) {
	record := filepath.Join(t.TempDir(), "bwrap-calls")
	t.Setenv("PATH", pathWithDir(writeFakeBwrap(t, record, false)))
	root, sb := newLaunchTestSandbox(t, true)

	if err := launchSandboxCheck(context.Background(), sb, io.Discard); err != nil {
		t.Fatalf("launchSandboxCheck() error = %v", err)
	}

	invocations := readBwrapInvocations(t, record)
	if len(invocations) != 1 {
		t.Fatalf("bwrap invocations = %q, want the one configured launch", invocations)
	}
	args := invocations[0]
	if !slices.Equal(args[len(args)-2:], []string{"--", "true"}) {
		t.Fatalf("launch command = %q, want it to end with the harmless command", args[len(args)-2:])
	}
	for _, seq := range [][]string{{"--ro-bind", "/", "/"}, {"--bind", root, root}, {"--chdir", root}} {
		if !containsSequence(args, seq) {
			t.Errorf("launch arguments %q, want %q", args, seq)
		}
	}
}

func TestBuildRuntimeSandboxLinuxAppliesExtraRoots(t *testing.T) {
	record := filepath.Join(t.TempDir(), "bwrap-calls")
	t.Setenv("PATH", pathWithDir(writeFakeBwrap(t, record, false)))
	root := evalSymlinksDir(t)
	extra := evalSymlinksDir(t)
	cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}

	sb, status, detail, err := buildRuntimeSandbox(&cfg, root, root, t.TempDir(), nil, runtimeBuildOptions{
		ExtraRoots: []string{extra},
	})
	if err != nil {
		t.Fatalf("buildRuntimeSandbox() error = %v", err)
	}
	if sb == nil || status != "active" {
		t.Fatalf("sandbox, status = %v, %q; want active sandbox", sb, status)
	}
	t.Cleanup(func() {
		if err := sb.Cleanup(); err != nil {
			t.Errorf("Cleanup() error = %v", err)
		}
	})

	if err := launchSandboxCheck(context.Background(), sb, io.Discard); err != nil {
		t.Fatalf("launchSandboxCheck() error = %v", err)
	}
	launched := false
	for _, args := range readBwrapInvocations(t, record) {
		if !containsSequence(args, []string{"--bind", root, root}) {
			continue
		}
		launched = true
		if !containsSequence(args, []string{"--bind", extra, extra}) {
			t.Errorf("launch arguments %q, want the extra root bound writable", args)
		}
	}
	if !launched {
		t.Fatalf("bwrap invocations = %q, want the configured sandbox launch", readBwrapInvocations(t, record))
	}
	if detail != "" {
		t.Errorf("detail = %q, want empty", detail)
	}
}

func TestBuildRuntimeSandboxLinuxRejectsInvalidExtraRoots(t *testing.T) {
	tests := []struct {
		name        string
		missing     bool
		wantErrPart string
	}{
		{name: "blocked root", wantErrPart: "overlaps blocked path"},
		{name: "missing root", missing: true, wantErrPart: "resolve path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "bwrap-calls")
			t.Setenv("PATH", pathWithDir(writeFakeBwrap(t, record, false)))
			project := evalSymlinksDir(t)
			extra := evalSymlinksDir(t)
			var blockedPaths []string
			if tt.missing {
				extra = filepath.Join(t.TempDir(), "missing")
			} else {
				blockedPaths = []string{extra}
			}
			cfg := config.Config{
				Sandbox: config.SandboxConfig{Enabled: true},
				Paths:   config.PathsConfig{BlockedPaths: blockedPaths},
			}

			sb, status, _, err := buildRuntimeSandbox(&cfg, project, project, t.TempDir(), nil, runtimeBuildOptions{
				ExtraRoots: []string{extra},
			})
			if err == nil {
				t.Fatal("buildRuntimeSandbox() error = nil, want the invalid extra root rejected")
			}
			if sb != nil || status != "" {
				t.Errorf("sandbox, status = %v, %q; want no downgraded sandbox decision", sb, status)
			}
			if !strings.Contains(err.Error(), "sandbox setup") || !strings.Contains(err.Error(), tt.wantErrPart) {
				t.Errorf("error = %v, want sandbox setup carrying %q", err, tt.wantErrPart)
			}
			if invocations := readBwrapInvocations(t, record); len(invocations) != 0 {
				t.Errorf("bwrap invocations = %q, want none", invocations)
			}
		})
	}
}

func TestLaunchSandboxCheckReportsProbeFailure(t *testing.T) {
	t.Setenv("PATH", pathWithDir(writeFakeBwrap(t, "", true)))
	_, sb := newLaunchTestSandbox(t, true)

	var stderr bytes.Buffer
	err := launchSandboxCheck(context.Background(), sb, &stderr)

	if err == nil {
		t.Fatal("launchSandboxCheck() error = nil, want the failed launch")
	}
	if !strings.Contains(err.Error(), "exit status 1") {
		t.Errorf("launchSandboxCheck() error = %v, want the failed exit status", err)
	}
	if !strings.Contains(stderr.String(), "simulated configured launch failure") {
		t.Errorf("stderr = %q, want bwrap's own diagnostic passed through", stderr.String())
	}
}

// TestLaunchSandboxCheckCancelsStartedProbe cancels a running launch, then
// asserts the context error and that the sandbox is still releasable.
func TestLaunchSandboxCheckCancelsStartedProbe(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("PATH", pathWithDir(writeBlockingFakeBwrap(t, marker)))
	_, sb := newLaunchTestSandbox(t, true)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stderr bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- launchSandboxCheck(ctx, sb, &stderr) }()

	waitForStartedMarker(t, marker)
	cancel()

	var err error
	select {
	case err = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("launchSandboxCheck() did not return after cancellation")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("launchSandboxCheck() error = %v, want context.Canceled", err)
	}
	if err := sb.Cleanup(); err != nil {
		t.Fatalf("Cleanup() after a cancelled launch error = %v", err)
	}
}

// TestLaunchSandboxCheckRespectsPreCancelledContext proves a context that is
// already done starts nothing and returns the context error.
func TestLaunchSandboxCheckRespectsPreCancelledContext(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "started")
	t.Setenv("PATH", pathWithDir(writeBlockingFakeBwrap(t, marker)))
	_, sb := newLaunchTestSandbox(t, true)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := launchSandboxCheck(ctx, sb, io.Discard)

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("launchSandboxCheck() error = %v, want context.Canceled", err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("stat(%q) = %v, want the cancelled launch to start nothing", marker, statErr)
	}
	if err := sb.Cleanup(); err != nil {
		t.Fatalf("Cleanup() after a cancelled launch error = %v", err)
	}
}

func TestLaunchSandboxCheckFailsClosedWithoutBwrap(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, sb := newLaunchTestSandbox(t, true)

	err := launchSandboxCheck(context.Background(), sb, io.Discard)

	if err == nil || !strings.Contains(err.Error(), "sandbox enabled but unavailable") {
		t.Fatalf("launchSandboxCheck() error = %v, want the fail-closed wrap error", err)
	}
}

func TestLaunchSandboxCheckRefusesDisabledSandbox(t *testing.T) {
	record := filepath.Join(t.TempDir(), "bwrap-calls")
	t.Setenv("PATH", pathWithDir(writeFakeBwrap(t, record, false)))
	_, sb := newLaunchTestSandbox(t, false)

	err := launchSandboxCheck(context.Background(), sb, io.Discard)

	if err == nil || !strings.Contains(err.Error(), "is not enabled") {
		t.Fatalf("launchSandboxCheck() error = %v, want a refusal instead of an unsandboxed run", err)
	}
	if invocations := readBwrapInvocations(t, record); len(invocations) != 0 {
		t.Fatalf("bwrap invocations = %q, want none", invocations)
	}
}

// TestSandboxCheckLaunchesConfiguredSandbox runs the real CLI with a recording
// bwrap stand-in, so it fails if the check only probes bwrap instead of running
// the configured launch.
func TestSandboxCheckLaunchesConfiguredSandbox(t *testing.T) {
	record := filepath.Join(t.TempDir(), "bwrap-calls")
	fakeDir := writeFakeBwrap(t, record, false)
	project := evalSymlinksDir(t)

	env := sandboxCheckChildEnv(t, t.TempDir(),
		"PATH="+pathWithDir(fakeDir),
		trustProjectConfigEnv+"=1",
	)
	stdout, stderr, code := runSandboxCheckProcess(t, project, env, "sandbox", "check")

	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stdout = %q; stderr = %q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "sandbox active") {
		t.Fatalf("stdout = %q, want the success line", stdout)
	}

	invocations := readBwrapInvocations(t, record)
	probed, launched := false, false
	for _, args := range invocations {
		if slices.Equal(args, []string{"--ro-bind", "/", "/", "true"}) {
			probed = true
		}
		if len(args) >= 2 && args[len(args)-2] == "--" && args[len(args)-1] == "true" &&
			containsSequence(args, []string{"--bind", project, project}) &&
			containsSequence(args, []string{"--chdir", project}) {
			launched = true
		}
	}
	if !probed {
		t.Errorf("bwrap invocations = %q, want the generic prerequisite probe", invocations)
	}
	if !launched {
		t.Fatalf("bwrap invocations = %q, want the configured sandbox launch", invocations)
	}
}

// TestSandboxCheckFailsWhenConfiguredLaunchFails keeps the generic probe working
// and fails only the configured launch, so a passing check cannot come from the
// probe alone.
func TestSandboxCheckFailsWhenConfiguredLaunchFails(t *testing.T) {
	fakeDir := writeFakeBwrap(t, "", true)
	project := evalSymlinksDir(t)

	env := sandboxCheckChildEnv(t, t.TempDir(),
		"PATH="+pathWithDir(fakeDir),
		trustProjectConfigEnv+"=1",
	)
	stdout, stderr, code := runSandboxCheckProcess(t, project, env, "sandbox", "check")

	if code != 1 {
		t.Fatalf("exit code = %d, want 1; stdout = %q; stderr = %q", code, stdout, stderr)
	}
	if strings.Contains(stdout, "sandbox active") {
		t.Fatalf("stdout = %q, want no success output", stdout)
	}
	for _, want := range []string{"start sandbox:", "simulated configured launch failure"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("stderr = %q, want it to contain %q", stderr, want)
		}
	}
}

// TestSandboxCheckLiveBubblewrap runs the real CLI through the host's actual
// bubblewrap with production paths. The sandbox-bwrap CI job requires its pass
// event, so a host without usable bubblewrap fails there rather than skipping.
func TestSandboxCheckLiveBubblewrap(t *testing.T) {
	bwrapPath, childPath := realBwrapOnPath(t)
	probe, err := exec.Command(bwrapPath, "--ro-bind", "/", "/", "true").CombinedOutput()
	if err != nil {
		t.Skipf("bubblewrap cannot create a namespace on this host: %v: %s", err, strings.TrimSpace(string(probe)))
	}

	project := evalSymlinksDir(t)
	env := sandboxCheckChildEnv(t, t.TempDir(),
		"PATH="+childPath,
		trustProjectConfigEnv+"=1",
	)
	stdout, stderr, code := runSandboxCheckProcess(t, project, env, "sandbox", "check")

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 through real bubblewrap; stderr = %q", code, stderr)
	}
	if !strings.Contains(stdout, "sandbox active") {
		t.Fatalf("stdout = %q, want the success line; stderr = %q", stdout, stderr)
	}
}

// evalSymlinksDir returns a temp directory with symlinks resolved, so it matches
// the project root the child resolves through getcwd.
func evalSymlinksDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp dir: %v", err)
	}
	return dir
}

// realBwrapOnPath returns the host's real bubblewrap binary and a PATH that
// still resolves system binaries but not the shell-script stand-in TestMain
// installs.
func realBwrapOnPath(t *testing.T) (string, string) {
	t.Helper()
	var keep []string
	bwrapPath := ""
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, "bwrap")
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			if !isELFBinary(candidate) {
				continue
			}
			if bwrapPath == "" {
				bwrapPath = candidate
			}
		}
		keep = append(keep, dir)
	}
	if bwrapPath == "" {
		t.Skip("no real bubblewrap binary on PATH: install bubblewrap to run the live sandbox check")
	}
	return bwrapPath, strings.Join(keep, string(os.PathListSeparator))
}

// isELFBinary reports whether path is a regular file holding an ELF image, which
// separates the host's bubblewrap from a shell-script stand-in.
func isELFBinary(path string) bool {
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	var magic [4]byte
	if _, err := io.ReadFull(file, magic[:]); err != nil {
		return false
	}
	return string(magic[:]) == "\x7fELF"
}
