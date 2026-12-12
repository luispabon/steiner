package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// enforcementTestExitStatus models a payload that ran and exited with a
// status, which production reports as *exec.ExitError.
type enforcementTestExitStatus struct{ code uint32 }

func (e enforcementTestExitStatus) Error() string {
	return fmt.Sprintf("exit status 0x%08X", e.code)
}

func (e enforcementTestExitStatus) ExitCode() int { return int(int32(e.code)) }

// bashSelfTestLaunches counts the launches that ran the session's Bash, so a
// test can tell a retry from a fixture launch.
func bashSelfTestLaunches(h *enforcementTestHarness) int {
	count := 0
	for _, call := range h.calls {
		if call.path == h.bashPath() {
			count++
		}
	}
	return count
}

func TestSelfTest_BashDLLInitRetry(t *testing.T) {
	dllInit := func() enforcementTestResult {
		return enforcementTestResult{err: enforcementTestExitStatus{code: bashProbeDLLInitFailed}}
	}
	happyFixtures := func(h *enforcementTestHarness) []enforcementTestResult {
		return fixtureResults(
			enforcementTestResult{stdout: enforcementTestDeniedLine},
			enforcementTestResult{stdout: enforcementTestCreatedLine, frame: h.frame(enforcementTestIdentity), ack: true, create: "x"},
		)
	}
	tests := []struct {
		name          string
		results       func(*enforcementTestHarness) []enforcementTestResult
		wantLaunches  int
		wantRetryNote bool
		wantErr       bool
	}{
		{
			name: "read-write launch retried once then succeeds",
			results: func(h *enforcementTestHarness) []enforcementTestResult {
				return append([]enforcementTestResult{dllInit()}, happyFixtures(h)...)
			},
			wantLaunches: 3,
		},
		{
			name: "read-only launch retried once then succeeds",
			results: func(h *enforcementTestHarness) []enforcementTestResult {
				results := happyFixtures(h)
				return append(results[:1], append([]enforcementTestResult{dllInit()}, results[1:]...)...)
			},
			wantLaunches: 3,
		},
		{
			name: "second DLL-init failure stops after two launches",
			results: func(*enforcementTestHarness) []enforcementTestResult {
				return []enforcementTestResult{dllInit(), dllInit()}
			},
			wantLaunches:  2,
			wantRetryNote: true,
			wantErr:       true,
		},
		{
			name: "other exit status is final",
			results: func(*enforcementTestHarness) []enforcementTestResult {
				return []enforcementTestResult{{err: enforcementTestExitStatus{code: 5}}}
			},
			wantLaunches: 1,
			wantErr:      true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newEnforcementTestHarness(t)
			h.results = tc.results(h)
			err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
			if got := bashSelfTestLaunches(h); got != tc.wantLaunches {
				t.Fatalf("bash launches = %d, want %d", got, tc.wantLaunches)
			}
			if h.released != h.wrapped {
				t.Fatalf("released = %d, want %d", h.released, h.wrapped)
			}
			if !tc.wantErr {
				if err != nil {
					t.Fatalf("selfTestWith() error = %v", err)
				}
				return
			}
			if !errors.Is(err, ErrSandboxConfigConflict) {
				t.Fatalf("selfTestWith() error = %v, want ErrSandboxConfigConflict", err)
			}
			if !strings.Contains(err.Error(), "not enforceable (read-write bash)") {
				t.Fatalf("error = %v, want the read-write bash conflict", err)
			}
			note := strings.Contains(err.Error(), "after one retry of exit status 0xC0000142")
			if note != tc.wantRetryNote {
				t.Fatalf("error = %v, retry note = %v, want %v", err, note, tc.wantRetryNote)
			}
		})
	}
}

func TestSelfTest_BashDLLInitRetryStopsOnCancellation(t *testing.T) {
	h := newEnforcementTestHarness(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	launches := 0
	deps := h.deps()
	deps.run = func(context.Context, *exec.Cmd) error {
		launches++
		cancel()
		return enforcementTestExitStatus{code: bashProbeDLLInitFailed}
	}
	err := h.sbx.selfTestWith(ctx, h.bashPath(), deps)
	if launches != 1 {
		t.Fatalf("launches = %d, want 1: cancellation must stop the retry", launches)
	}
	if !errors.Is(err, ErrSandboxConfigConflict) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxConfigConflict", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	if strings.Contains(err.Error(), "after one retry") {
		t.Fatalf("error = %v, want no retry note after cancellation", err)
	}
	if h.released != h.wrapped {
		t.Fatalf("released = %d, want %d", h.released, h.wrapped)
	}
}

func TestSelfTest_BashDeadlineStopsRetryEvenOnLateSentinel(t *testing.T) {
	h := newEnforcementTestHarness(t)
	deps := h.deps()
	deps.runTimeout = 20 * time.Millisecond
	deps.runDrain = 20 * time.Millisecond
	launches := 0
	deps.run = func(ctx context.Context, _ *exec.Cmd) error {
		launches++
		<-ctx.Done()
		// A process that exits late with the retryable status is not a
		// completed natural launch.
		return enforcementTestExitStatus{code: bashProbeDLLInitFailed}
	}
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), deps)
	if launches != 1 || bashSelfTestLaunches(h) != 1 {
		t.Fatalf("bash launches = %d/%d, want 1: a deadline must not retry", launches, bashSelfTestLaunches(h))
	}
	if !errors.Is(err, ErrSandboxConfigConflict) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxConfigConflict wrapping context.DeadlineExceeded", err)
	}
	if strings.Contains(err.Error(), "after one retry") {
		t.Fatalf("error = %v, want no retry note after a deadline", err)
	}
}

func TestSelfTest_BashDrainFailureIsFinal(t *testing.T) {
	h := newEnforcementTestHarness(t)
	h.results = []enforcementTestResult{{err: exec.ErrWaitDelay}}
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if got := bashSelfTestLaunches(h); got != 1 {
		t.Fatalf("bash launches = %d, want 1: a drain failure is final", got)
	}
	if !errors.Is(err, ErrSandboxConfigConflict) || !errors.Is(err, exec.ErrWaitDelay) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxConfigConflict wrapping exec.ErrWaitDelay", err)
	}
	if h.released != h.wrapped {
		t.Fatalf("released = %d, want %d", h.released, h.wrapped)
	}
}

func TestSelfTest_EnforcementFailureNotRetried(t *testing.T) {
	h := newEnforcementTestHarness(t)
	h.results = fixtureResults(
		enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x"},
		enforcementTestResult{},
	)
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if !errors.Is(err, ErrSandboxSelfTest) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest", err)
	}
	if !strings.Contains(err.Error(), "created=1") {
		t.Fatalf("error = %v, want the reported creation", err)
	}
	if got := bashSelfTestLaunches(h); got != 2 {
		t.Fatalf("bash launches = %d, want 2", got)
	}
	if len(h.calls) != 3 {
		t.Fatalf("launches = %d, want 3: a reported enforcement failure is never retried", len(h.calls))
	}
}
