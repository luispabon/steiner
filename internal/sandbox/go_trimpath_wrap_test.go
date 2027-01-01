package sandbox

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// TestBuildBwrapCmdGoTrimpath pins the Linux injection point: the wrapped
// environment carries the merged GOFLAGS for worktree commands only, and a
// caller-supplied GOFLAGS stays last.
func TestBuildBwrapCmdGoTrimpath(t *testing.T) {
	tests := []struct {
		name   string
		cmdDir func(root string) string
		extra  []string
		want   []string
	}{
		{
			name:   "worktree command",
			cmdDir: worktreeDir,
			want:   []string{"PATH=/usr/bin", "GOFLAGS=-trimpath"},
		},
		{
			name:   "project root command",
			cmdDir: func(root string) string { return root },
			want:   []string{"PATH=/usr/bin"},
		},
		{
			name:   "caller GOFLAGS stays last",
			cmdDir: worktreeDir,
			extra:  []string{"GOFLAGS=-trimpath=false"},
			want:   []string{"PATH=/usr/bin", "GOFLAGS=-trimpath=false"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			recorder := &goFlagsRecorder{}
			s := newGoTrimpathSandbox(config.SandboxConfig{Enabled: true, GoTrimpath: true}, root, root, recorder.run)
			cmd := exec.CommandContext(t.Context(), "go", "test", "./...")
			cmd.Dir = tt.cmdDir(root)
			cmd.Env = []string{"PATH=/usr/bin"}

			wrapped := s.buildBwrapCmd(cmd, nil, tt.extra, nil)
			if !slices.Equal(wrapped.Env, tt.want) {
				t.Fatalf("wrapped Env = %q, want %q", wrapped.Env, tt.want)
			}
		})
	}
}

// TestMXCGoTrimpathPolicyEnv pins the Windows injection point: the policy
// environment carries one case-insensitive GOFLAGS entry, merged for worktree
// commands, with the caller's entry winning.
func TestMXCGoTrimpathPolicyEnv(t *testing.T) {
	tests := []struct {
		name    string
		cmdDir  func(root string) string
		workDir func(root string) string
		extra   []string
		want    string
	}{
		{
			name:   "worktree command",
			cmdDir: worktreeDir,
			want:   "-mod=mod -trimpath",
		},
		{
			name:    "work directory in the worktrees tree",
			cmdDir:  func(root string) string { return root },
			workDir: worktreeDir,
			want:    "-mod=mod -trimpath",
		},
		{
			name:   "project root command",
			cmdDir: func(root string) string { return root },
			want:   "-mod=mod",
		},
		{
			name:   "caller GOFLAGS wins",
			cmdDir: worktreeDir,
			extra:  []string{"GOFLAGS=-trimpath=false"},
			want:   "-trimpath=false",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			workDir := root
			if tt.workDir != nil {
				workDir = tt.workDir(root)
			}
			recorder := &goFlagsRecorder{value: "-mod=mod"}
			s := newGoTrimpathSandbox(config.SandboxConfig{GoTrimpath: true}, root, workDir, recorder.run)

			got := s.mxcPolicyEnvForDir([]string{`PATH=C:\tools`, "goflags=-mod=mod"}, tt.extra, tt.cmdDir(root))
			if value := envValue(got, "GOFLAGS", true); value != tt.want {
				t.Fatalf("GOFLAGS = %q, want %q (env %q)", value, tt.want, got)
			}
			entries := 0
			for _, entry := range got {
				name, _, ok := strings.Cut(entry, "=")
				if ok && strings.EqualFold(name, "GOFLAGS") {
					entries++
				}
			}
			if entries != 1 {
				t.Errorf("policy env holds %d GOFLAGS entries, want 1 (env %q)", entries, got)
			}
		})
	}
}
