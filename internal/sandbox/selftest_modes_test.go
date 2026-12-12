package sandbox

import (
	"errors"
	"strings"
	"testing"
)

func TestSelfTest_RequiresRealPolicies(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*enforcementTestHarness)
	}{
		{
			name:   "runtime not attached",
			mutate: func(h *enforcementTestHarness) { h.sbx.mxc = nil },
		},
		{
			name:   "sandbox disabled",
			mutate: func(h *enforcementTestHarness) { h.sbx.cfg.Enabled = false },
		},
		{
			name:   "helper missing",
			mutate: func(h *enforcementTestHarness) { h.sbx.mxc.files.Helper = nil },
		},
		{
			name: "helper path empty",
			mutate: func(h *enforcementTestHarness) {
				h.sbx.mxc.files.Helper = &enforcementTestHeldFile{}
			},
		},
		{
			name:   "write root empty",
			mutate: func(h *enforcementTestHarness) { h.sbx.writeRoot = "" },
		},
		{
			name: "bash path empty",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newEnforcementTestHarness(t)
			if tc.mutate != nil {
				tc.mutate(h)
			}
			bash := h.bashPath()
			if tc.name == "bash path empty" {
				bash = ""
			}
			err := h.sbx.selfTest(t.Context(), bash)
			if !errors.Is(err, ErrSandboxConfigConflict) {
				t.Fatalf("selfTest() error = %v, want ErrSandboxConfigConflict", err)
			}
			if errors.Is(err, ErrSandboxSelfTest) {
				t.Fatalf("selfTest() error = %v, must not be ErrSandboxSelfTest", err)
			}
			if len(h.calls) != 0 {
				t.Fatalf("wrapped calls = %d, want none", len(h.calls))
			}
		})
	}
}

func TestSelfTest_BashPolicyFailures(t *testing.T) {
	errBoom := errors.New("policy rejected")
	tests := []struct {
		name       string
		wrapErr    error
		results    []enforcementTestResult
		wantRuns   int
		wantDetail string
	}{
		{
			name:     "wrap failure",
			wrapErr:  errBoom,
			wantRuns: 1,
		},
		{
			name: "read-write exit failure keeps the first stderr line",
			results: []enforcementTestResult{
				{stderr: "first line\nsecond line\n", err: errBoom},
			},
			wantRuns:   1,
			wantDetail: "first line",
		},
		{
			name: "read-only exit failure",
			results: []enforcementTestResult{
				{},
				{stderr: "read-only policy failed\n", err: errBoom},
			},
			wantRuns:   2,
			wantDetail: "read-only policy failed",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newEnforcementTestHarness(t)
			h.wrapErr = tc.wrapErr
			h.results = tc.results
			err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
			if !errors.Is(err, ErrSandboxConfigConflict) {
				t.Fatalf("selfTestWith() error = %v, want ErrSandboxConfigConflict", err)
			}
			if !errors.Is(err, errBoom) {
				t.Fatalf("error = %v, want the underlying cause", err)
			}
			if !strings.Contains(err.Error(), "not enforceable") {
				t.Fatalf("error = %v, want the not enforceable message", err)
			}
			if tc.wantDetail != "" && !strings.Contains(err.Error(), tc.wantDetail) {
				t.Fatalf("error = %v, want detail %q", err, tc.wantDetail)
			}
			if strings.Contains(err.Error(), "second line") {
				t.Fatalf("error = %v, must not carry the full stderr", err)
			}
			if len(h.calls) != tc.wantRuns {
				t.Fatalf("runs = %d, want %d", len(h.calls), tc.wantRuns)
			}
			if h.released != h.wrapped {
				t.Fatalf("released = %d, want %d", h.released, h.wrapped)
			}
		})
	}
}

func TestSelfTest_FixtureLaunchFailure(t *testing.T) {
	errBoom := errors.New("launch refused")
	h := newEnforcementTestHarness(t)
	h.results = []enforcementTestResult{
		{},
		{},
		{stderr: "launch refused\n", err: errBoom},
	}
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if !errors.Is(err, ErrSandboxSelfTest) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest", err)
	}
	if !errors.Is(err, errBoom) {
		t.Fatalf("error = %v, want the underlying cause", err)
	}
	if !strings.Contains(err.Error(), "launch refused") {
		t.Fatalf("error = %v, want the launch detail", err)
	}
	if len(h.calls) != 3 {
		t.Fatalf("runs = %d, want 3", len(h.calls))
	}
	if h.released != h.wrapped {
		t.Fatalf("released = %d, want %d", h.released, h.wrapped)
	}
}

func TestSelfTest_WriteWrapFailure(t *testing.T) {
	errBoom := errors.New("policy rejected")
	h := newEnforcementTestHarness(t)
	h.results = fixtureResults(enforcementTestResult{stdout: enforcementTestDeniedLine}, enforcementTestResult{})
	h.wrapErr = errBoom
	h.wrapErrRun = 3
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if !errors.Is(err, ErrSandboxSelfTest) || !errors.Is(err, errBoom) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest wrapping the wrap failure", err)
	}
	if !strings.Contains(err.Error(), h.probePathQuoted()) {
		t.Fatalf("error = %v, want the quoted probe path %s", err, h.probePathQuoted())
	}
	if len(h.holds) != 0 || len(h.held) != 0 {
		t.Fatalf("holds = %d/%d, want none for a launch that never attested", len(h.holds), len(h.held))
	}
}
