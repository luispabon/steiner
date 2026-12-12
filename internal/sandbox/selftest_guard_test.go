package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestSelfTest_ProbeNameFailures(t *testing.T) {
	errBoom := errors.New("entropy unavailable")
	tests := []struct {
		name  string
		setup func(*enforcementTestHarness)
	}{
		{
			name:  "name generation fails",
			setup: func(h *enforcementTestHarness) { h.nameErr = errBoom },
		},
		{
			name:  "name is not 16 lowercase hex characters",
			setup: func(h *enforcementTestHarness) { h.stem = "NOT-HEX" },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newEnforcementTestHarness(t)
			h.results = []enforcementTestResult{{}, {}}
			tc.setup(h)
			err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
			if !errors.Is(err, ErrSandboxSelfTest) {
				t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest", err)
			}
			if len(h.calls) != 2 {
				t.Fatalf("runs = %d, want the two bash runs", len(h.calls))
			}
		})
	}
}

func TestSelfTest_ProbePathExists(t *testing.T) {
	h := newEnforcementTestHarness(t)
	h.results = []enforcementTestResult{{}, {}}
	if err := os.WriteFile(h.probePath(), []byte("x"), 0o600); err != nil {
		t.Fatalf("seed probe path: %v", err)
	}
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if !errors.Is(err, ErrSandboxSelfTest) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest", err)
	}
	if !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("error = %v, want the existing-entry refusal", err)
	}
	if len(h.calls) != 2 {
		t.Fatalf("runs = %d, want the two bash runs", len(h.calls))
	}
	data, readErr := os.ReadFile(h.probePath())
	if readErr != nil || string(data) != "x" {
		t.Fatalf("preexisting entry = %q, %v; want it untouched", data, readErr)
	}
}

func TestSelfTest_Cancellation(t *testing.T) {
	h := newEnforcementTestHarness(t)
	h.results = []enforcementTestResult{
		{},
		{},
		{err: context.Canceled},
	}
	err := h.sbx.selfTestWith(t.Context(), h.bashPath(), h.deps())
	if !errors.Is(err, ErrSandboxSelfTest) {
		t.Fatalf("selfTestWith() error = %v, want ErrSandboxSelfTest", err)
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
}

func TestSelfTest_RunnerHonoursCancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := runSelftestCommand(ctx, &exec.Cmd{Path: "must-not-run"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("runSelftestCommand() error = %v, want context.Canceled", err)
	}
}

func TestSelfTestRandomNames(t *testing.T) {
	first, err := selftestRandomName()
	if err != nil {
		t.Fatalf("selftestRandomName() error = %v", err)
	}
	second, err := selftestRandomName()
	if err != nil {
		t.Fatalf("selftestRandomName() error = %v", err)
	}
	if !selftestValidStem(first) || !selftestValidStem(second) {
		t.Fatalf("names %q and %q are not valid 16 hex character stems", first, second)
	}
	if first == second {
		t.Fatalf("two generated names are identical: %q", first)
	}

	tokenA, err := selftestRandomToken()
	if err != nil {
		t.Fatalf("selftestRandomToken() error = %v", err)
	}
	tokenB, err := selftestRandomToken()
	if err != nil {
		t.Fatalf("selftestRandomToken() error = %v", err)
	}
	if !selftestValidToken(tokenA) || !selftestValidToken(tokenB) {
		t.Fatalf("tokens %q and %q are not valid %d hex character tokens", tokenA, tokenB, selftestTokenLength)
	}
	if tokenA == tokenB {
		t.Fatalf("two generated tokens are identical: %q", tokenA)
	}
	if selftestValidToken(strings.Repeat("A", selftestTokenLength)) {
		t.Fatal("an uppercase token was accepted")
	}
}

func TestParseSelftestFixtureLine(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    selftestFixtureLine
		wantErr bool
	}{
		{name: "denied", output: enforcementTestDeniedLine, want: selftestFixtureLine{created: 0, errCode: 5}},
		{name: "created", output: enforcementTestCreatedLine, want: selftestFixtureLine{created: 1, errCode: 0}},
		{name: "multi-digit code", output: "steiner-selftest attempted=1 created=0 err=125\n", want: selftestFixtureLine{created: 0, errCode: 125}},
		{name: "missing newline", output: "steiner-selftest attempted=1 created=0 err=5", wantErr: true},
		{name: "two lines", output: enforcementTestDeniedLine + "\n", wantErr: true},
		{name: "carriage return", output: "steiner-selftest attempted=1 created=0 err=5\r\n", wantErr: true},
		{name: "double space", output: "steiner-selftest attempted=1 created=0  err=5\n", wantErr: true},
		{name: "trailing space", output: "steiner-selftest attempted=1 created=0 err=5 \n", wantErr: true},
		{name: "tab separated", output: "steiner-selftest\tattempted=1 created=0 err=5\n", wantErr: true},
		{name: "missing attempted", output: "steiner-selftest created=0 err=5\n", wantErr: true},
		{name: "attempted not one", output: "steiner-selftest attempted=0 created=0 err=5\n", wantErr: true},
		{name: "created two", output: "steiner-selftest attempted=1 created=2 err=5\n", wantErr: true},
		{name: "created signed", output: "steiner-selftest attempted=1 created=+1 err=0\n", wantErr: true},
		{name: "negative err", output: "steiner-selftest attempted=1 created=0 err=-5\n", wantErr: true},
		{name: "empty err", output: "steiner-selftest attempted=1 created=0 err=\n", wantErr: true},
		{name: "non-numeric err", output: "steiner-selftest attempted=1 created=0 err=abc\n", wantErr: true},
		{name: "extra field", output: "steiner-selftest attempted=1 created=0 err=5 extra\n", wantErr: true},
		{name: "empty", output: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseSelftestFixtureLine(tc.output)
			if (err != nil) != tc.wantErr {
				t.Fatalf("parseSelftestFixtureLine(%q) error = %v, wantErr %v", tc.output, err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if got != tc.want {
				t.Fatalf("parseSelftestFixtureLine(%q) = %+v, want %+v", tc.output, got, tc.want)
			}
		})
	}
}

func TestSelftestBufferBoundsOutput(t *testing.T) {
	buf := &selftestBuffer{limit: 8}
	if n, err := buf.Write([]byte("abcdefghij")); err != nil || n != 10 {
		t.Fatalf("Write() = %d, %v, want 10, nil", n, err)
	}
	if got := buf.String(); got != "abcdefgh..." {
		t.Fatalf("String() = %q, want the bounded prefix and ellipsis", got)
	}
	if _, err := buf.Write([]byte("more")); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if got := buf.String(); got != "abcdefgh..." {
		t.Fatalf("String() = %q after another write, want the bounded prefix", got)
	}
}

// selftestProbeExists is exercised through the host outcomes; this checks the
// plain missing-entry contract it relies on.
func TestSelftestProbeExists(t *testing.T) {
	h := newEnforcementTestHarness(t)
	if exists, err := selftestProbeExists(h.probePath(), h.deps()); err != nil || exists {
		t.Fatalf("selftestProbeExists(missing) = %v, %v; want false, nil", exists, err)
	}
	if err := os.WriteFile(h.probePath(), []byte("x"), 0o600); err != nil {
		t.Fatalf("seed probe: %v", err)
	}
	if exists, err := selftestProbeExists(h.probePath(), h.deps()); err != nil || !exists {
		t.Fatalf("selftestProbeExists(present) = %v, %v; want true, nil", exists, err)
	}
	h.statErr = errors.New("stat refused")
	if exists, err := selftestProbeExists(h.probePath(), h.deps()); err == nil || exists {
		t.Fatalf("selftestProbeExists(failing stat) = %v, %v; want the stat error", exists, err)
	}
}
