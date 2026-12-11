package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestSelfTest_WriteOutcomes(t *testing.T) {
	token := enforcementTestToken
	frame := enforcementTestFrame(token)
	otherToken := strings.Repeat("f", selftestTokenLength)
	denied := enforcementTestResult{stdout: enforcementTestDeniedLine}
	tests := []selftestOutcome{
		{
			name:        "attested success removes the verified object",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: frame, ack: true},
			wantRemoved: true,
			wantRuns:    4,
			wantHolds:   1,
		},
		{
			name:        "launcher diagnostics around the frame are tolerated",
			ro:          denied,
			rw:          enforcementTestResult{stderr: "launcher: starting\n", stdout: enforcementTestCreatedLine, create: "x", frame: frame, ack: true},
			wantRemoved: true,
			wantRuns:    4,
			wantHolds:   1,
		},
		{
			name:     "write denied",
			ro:       denied,
			rw:       enforcementTestResult{stdout: enforcementTestDeniedLine},
			wantErr:  true,
			wantRuns: 4,
			wantText: "want created=1 err=0",
		},
		{
			name:        "created without attestation leaves the unknown entry",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x"},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    4,
			wantText:    "without attesting",
		},
		{
			name:        "frame from another launch",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: enforcementTestFrame(otherToken)},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    4,
			wantText:    "not this launch's token",
		},
		{
			name:        "malformed frame",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: selftestAttestFramePrefix + "nonsense"},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    4,
			wantText:    "no file field",
		},
		{
			name:        "frame without a newline",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: frame, nonl: true},
			wantErr:     true,
			wantPresent: true,
			wantRuns:    4,
			wantText:    "without attesting",
		},
		{
			name:        "frame split across writes",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: frame, split: true, ack: true},
			wantRemoved: true,
			wantRuns:    4,
			wantHolds:   1,
		},
		{
			name:        "duplicate attestation",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: frame, frame2: frame, ack: true},
			wantErr:     true,
			wantRemoved: true,
			wantRuns:    4,
			wantHolds:   1,
			wantText:    "more than one",
		},
		{
			name:        "identity mismatch leaves the lookalike",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: frame},
			setup:       func(_ *testing.T, h *enforcementTestHarness) { h.holdErr = errors.New("identity mismatch") },
			wantErr:     true,
			wantPresent: true,
			wantRuns:    4,
			wantHolds:   1,
			wantText:    "identity mismatch",
		},
		{
			name:      "attested object missing",
			ro:        denied,
			rw:        enforcementTestResult{stdout: enforcementTestCreatedLine, frame: frame},
			wantErr:   true,
			wantRuns:  4,
			wantHolds: 1,
			wantText:  "verify the attested fixture object",
		},
		{
			name:        "cleanup failure keeps the verified object",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: frame, ack: true},
			setup:       func(_ *testing.T, h *enforcementTestHarness) { h.removeErr = errors.New("remove refused") },
			wantErr:     true,
			wantPresent: true,
			wantRuns:    4,
			wantHolds:   1,
			wantText:    "remove the attested fixture object",
		},
		{
			name:        "post-create failure still cleans up",
			ro:          denied,
			rw:          enforcementTestResult{stdout: "steiner-selftest attempted=1 created=1 err=5\n", create: "x", frame: frame, ack: true},
			wantErr:     true,
			wantRemoved: true,
			wantRuns:    4,
			wantHolds:   1,
		},
		{
			name:        "extra output line cleans up",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine + "extra\n", create: "x", frame: frame, ack: true},
			wantErr:     true,
			wantRemoved: true,
			wantRuns:    4,
			wantHolds:   1,
		},
		{
			name:        "command failure after attestation cleans up",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: frame, ack: true, err: errors.New("fixture died")},
			wantErr:     true,
			wantRemoved: true,
			wantRuns:    4,
			wantHolds:   1,
			wantText:    "fixture died",
		},
		{
			name:        "cancellation before attestation leaves the entry",
			ro:          denied,
			rw:          enforcementTestResult{create: "x", err: context.Canceled},
			wantErr:     true,
			wantPresent: true,
			wantIs:      context.Canceled,
			wantRuns:    4,
		},
		{
			name:        "cancellation after attestation cleans up",
			ro:          denied,
			rw:          enforcementTestResult{stdout: enforcementTestCreatedLine, create: "x", frame: frame, ack: true, err: context.Canceled},
			wantErr:     true,
			wantRemoved: true,
			wantIs:      context.Canceled,
			wantRuns:    4,
			wantHolds:   1,
		},
		{
			name:     "attestation token unavailable",
			ro:       denied,
			setup:    func(_ *testing.T, h *enforcementTestHarness) { h.tokenErr = errors.New("entropy unavailable") },
			wantErr:  true,
			wantRuns: 3,
			wantText: "entropy unavailable",
		},
		{
			name:     "attestation token not 32 lowercase hex characters",
			ro:       denied,
			setup:    func(_ *testing.T, h *enforcementTestHarness) { h.tokenBad = true },
			wantErr:  true,
			wantRuns: 3,
			wantText: "lowercase hex",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			runSelftestOutcome(t, tc)
		})
	}
}
