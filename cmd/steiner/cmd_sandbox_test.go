package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/sandbox"
)

func TestReportSandboxCheckStatuses(t *testing.T) {
	cleanupErr := errors.New("cleanup failed")

	tests := []struct {
		name        string
		status      string
		detail      string
		sandbox     *sandbox.Sandbox
		cleanupErr  error
		wantExit    int
		wantErr     string
		wantOutput  string
		wantCleanup bool
	}{
		{
			name:        "active",
			status:      "active",
			sandbox:     &sandbox.Sandbox{},
			wantExit:    0,
			wantOutput:  "sandbox active",
			wantCleanup: true,
		},
		{
			name:        "active with failed release",
			status:      "active",
			sandbox:     &sandbox.Sandbox{},
			cleanupErr:  cleanupErr,
			wantExit:    1,
			wantErr:     "release sandbox: cleanup failed",
			wantCleanup: true,
		},
		{
			name:     "active without a sandbox",
			status:   "active",
			wantExit: 1,
			wantErr:  "no sandbox was constructed",
		},
		{
			name:     "unavailable",
			status:   "unavailable",
			detail:   "windows build 26100.1000 is older than the MXC minimum build 26100.9278",
			wantExit: sandboxCheckUnavailableExit,
			wantErr:  "sandbox unavailable on this host: windows build 26100.1000",
		},
		{
			name:     "unavailable without a reason",
			status:   "unavailable",
			wantExit: sandboxCheckUnavailableExit,
			wantErr:  "sandbox unavailable on this host",
		},
		{
			name:     "bypassed",
			status:   "bypassed",
			detail:   "sandbox.enabled=false",
			wantExit: sandboxCheckUnavailableExit,
			wantErr:  "sandbox is disabled for this run: sandbox.enabled=false",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cleanupCalls := 0
			restore := sandboxCheckCleanup
			sandboxCheckCleanup = func(*sandbox.Sandbox) error {
				cleanupCalls++
				return tc.cleanupErr
			}
			t.Cleanup(func() { sandboxCheckCleanup = restore })

			var out bytes.Buffer
			err := reportSandboxCheck(&out, tc.sandbox, tc.status, tc.detail)

			if tc.wantExit != 0 {
				if got := exitStatus(err); got != tc.wantExit {
					t.Errorf("exitStatus() = %d, want %d", got, tc.wantExit)
				}
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("reportSandboxCheck() error = %v, want nil", err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("reportSandboxCheck() error = %v, want it to contain %q", err, tc.wantErr)
			}
			if got := out.String(); !strings.Contains(got, tc.wantOutput) {
				t.Errorf("output = %q, want it to contain %q", got, tc.wantOutput)
			}
			wantCleanupCalls := 0
			if tc.wantCleanup {
				wantCleanupCalls = 1
			}
			if cleanupCalls != wantCleanupCalls {
				t.Errorf("cleanup calls = %d, want %d", cleanupCalls, wantCleanupCalls)
			}
		})
	}
}

func TestExitStatusDefaultsToOne(t *testing.T) {
	if got := exitStatus(errors.New("start sandbox: broken")); got != 1 {
		t.Errorf("exitStatus() = %d, want 1", got)
	}
}

func TestRootCommandRegistersSandboxCheck(t *testing.T) {
	root := newRootCommand()
	cmd, _, err := root.Find([]string{"sandbox", "check"})
	if err != nil {
		t.Fatalf("Find(sandbox check) error = %v", err)
	}
	if cmd == nil || cmd.Name() != "check" {
		t.Fatalf("Find(sandbox check) = %v, want the check command", cmd)
	}
	if cmd.Parent() == nil || cmd.Parent().Name() != "sandbox" {
		t.Fatalf("check command parent = %v, want sandbox", cmd.Parent())
	}
}
