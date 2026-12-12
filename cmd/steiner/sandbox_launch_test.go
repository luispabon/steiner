package main

import (
	"bytes"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSandboxLaunchAndSelfTestCommandsRegistered(t *testing.T) {
	root := newRootCommand()
	for _, name := range []string{sandboxLaunchCommandName, sandboxSelfTestCommandName} {
		t.Run(name, func(t *testing.T) {
			cmd, _, err := root.Find([]string{name})
			if err != nil {
				t.Fatalf("Find(%q) error = %v", name, err)
			}
			if cmd.Name() != name {
				t.Fatalf("Find(%q) resolved %q", name, cmd.Name())
			}
			if !cmd.Hidden {
				t.Error("command is not hidden")
			}
			if !cmd.DisableFlagParsing {
				t.Error("command parses flags, want raw arguments")
			}
		})
	}
}

func TestSandboxLaunchHelperPassesArgumentsUnchanged(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: sandboxLaunchCommandName,
			args: []string{
				"--desktop", `WinSta0\steiner`,
				"--parent", "4242:133700000000000000",
				"--resume", "--help",
				"--", `C:\mxc.exe`, `C:\policy.json`,
				"--", "cmd.exe", "/c", "", "",
			},
		},
		{
			name: sandboxSelfTestCommandName,
			args: []string{"write", "", "--resume", "--help"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			var exitCode int
			ran := false
			cmd := newSandboxHelperCommand(tt.name, func(args []string) int {
				ran = true
				got = args
				return 125
			}, func(code int) { exitCode = code })
			cmd.SetArgs(tt.args)

			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if !ran {
				t.Fatal("helper did not run")
			}
			if !slices.Equal(got, tt.args) {
				t.Fatalf("helper args = %q, want %q", got, tt.args)
			}
			if exitCode != 125 {
				t.Fatalf("exit code = %d, want the helper's 125", exitCode)
			}
		})
	}
}

func TestSandboxLaunchHelperProcessExitStatus(t *testing.T) {
	helper := mustBuildCLIHelperBinary(t)

	t.Run(sandboxLaunchCommandName, func(t *testing.T) {
		stdout, stderr, code := runSandboxHelperProcess(t, helper, sandboxLaunchCommandName, "--unknown")
		if code != 125 {
			t.Fatalf("exit code = %d, want the helper's setup code 125; stderr = %q", code, stderr)
		}
		if !strings.HasPrefix(stderr, "steiner sandbox-launch: ") {
			t.Fatalf("stderr = %q, want one sandbox-launch refusal line", stderr)
		}
		if stdout != "" {
			t.Fatalf("stdout = %q, want empty", stdout)
		}
	})

	t.Run(sandboxSelfTestCommandName, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "probe")
		stdout, stderr, code := runSandboxHelperProcess(t, helper, sandboxSelfTestCommandName, "write", path)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0; stderr = %q", code, stderr)
		}
		if want := "steiner-selftest attempted=1 created=1 err=0\n"; stdout != want {
			t.Fatalf("stdout = %q, want %q", stdout, want)
		}
		if stderr != "" {
			t.Fatalf("stderr = %q, want empty", stderr)
		}
	})

	t.Run("malformed "+sandboxSelfTestCommandName, func(t *testing.T) {
		stdout, stderr, code := runSandboxHelperProcess(t, helper, sandboxSelfTestCommandName)
		if code != 2 {
			t.Fatalf("exit code = %d, want 2 for malformed arguments", code)
		}
		if stdout != "" || stderr != "" {
			t.Fatalf("output = %q/%q, want nothing", stdout, stderr)
		}
	})
}

// runSandboxHelperProcess runs the CLI helper wrapper with argv and returns its
// output streams and exit status.
func runSandboxHelperProcess(t *testing.T, helper string, argv ...string) (string, string, int) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	cmd := exec.Command(helper, argv...)
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), stderr.String(), 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run helper %q: %v", argv, err)
	}
	return stdout.String(), stderr.String(), exitErr.ExitCode()
}
