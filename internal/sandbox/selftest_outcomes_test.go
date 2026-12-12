package sandbox

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func enforcementTestFrame(token string) string {
	return selftestAttestFramePrefix + token + selftestAttestFileField + enforcementTestIdentity
}

// selftestOutcome is one fixture outcome the self-test must classify.
type selftestOutcome struct {
	name    string
	ro      enforcementTestResult
	rw      enforcementTestResult
	setup   func(*testing.T, *enforcementTestHarness)
	wantErr bool
	wantIs  error
	// wantRemoved and wantPresent describe the probe path after the self-test.
	wantRemoved bool
	wantPresent bool
	wantRuns    int
	wantHolds   int
	wantText    string
}

func runSelftestOutcome(t *testing.T, tc selftestOutcome) {
	t.Helper()
	h := newEnforcementTestHarness(t)
	h.results = fixtureResults(tc.ro, tc.rw)
	if tc.setup != nil {
		tc.setup(t, h)
	}
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if (err != nil) != tc.wantErr {
		t.Fatalf("selfTestWith() error = %v, wantErr %v", err, tc.wantErr)
	}
	if err != nil {
		if !errors.Is(err, ErrSandboxSelfTest) {
			t.Fatalf("error = %v, want ErrSandboxSelfTest", err)
		}
		if errors.Is(err, ErrSandboxConfigConflict) {
			t.Fatalf("error = %v, must not be ErrSandboxConfigConflict", err)
		}
		if !strings.Contains(err.Error(), h.probePathQuoted()) {
			t.Fatalf("error = %v, want the quoted probe path %s", err, h.probePathQuoted())
		}
		if tc.wantIs != nil && !errors.Is(err, tc.wantIs) {
			t.Fatalf("error = %v, want it to wrap %v", err, tc.wantIs)
		}
		if tc.wantText != "" && !strings.Contains(err.Error(), tc.wantText) {
			t.Fatalf("error = %v, want text %q", err, tc.wantText)
		}
	}
	if len(h.calls) != tc.wantRuns {
		t.Fatalf("runs = %d, want %d", len(h.calls), tc.wantRuns)
	}
	if len(h.holds) != tc.wantHolds {
		t.Fatalf("hold attempts = %d, want %d", len(h.holds), tc.wantHolds)
	}
	if h.released != h.wrapped {
		t.Fatalf("released = %d, want %d", h.released, h.wrapped)
	}
	_, statErr := os.Lstat(h.probePath())
	switch {
	case tc.wantRemoved:
		if !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("probe still exists (err %v), want removed", statErr)
		}
		if len(h.held) == 0 || !h.held[len(h.held)-1].removed {
			t.Fatal("probe was removed without the verified handle's disposition")
		}
	case tc.wantPresent:
		if statErr != nil {
			t.Fatalf("probe missing (err %v), want the unknown entry left in place", statErr)
		}
	}
}

func TestSelfTest_ReadOnlyOutcomes(t *testing.T) {
	tests := []selftestOutcome{
		{
			name:        "write allowed",
			ro:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x"},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    3,
			wantText:    "want created=0",
		},
		{
			name:     "no denial code",
			ro:       enforcementTestResult{stdout: "steiner-selftest attempted=1 created=0 err=0\n"},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:     "missing line",
			ro:       enforcementTestResult{},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:     "short line",
			ro:       enforcementTestResult{stdout: "steiner-selftest attempted=1 created=0 err="},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:     "extra line",
			ro:       enforcementTestResult{stdout: enforcementTestDeniedLine + "extra\n"},
			wantErr:  true,
			wantRuns: 3,
		},
		{
			name:        "unexpected creation",
			ro:          enforcementTestResult{stdout: enforcementTestDeniedLine, create: "x"},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    3,
			wantText:    "probe path exists",
		},
		{
			name:     "launch failure",
			ro:       enforcementTestResult{stderr: "read-only fixture launch failed\n", err: errors.New("boom")},
			wantErr:  true,
			wantRuns: 3,
			wantText: "boom",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runSelftestOutcome(t, tc)
		})
	}
}
