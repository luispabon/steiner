package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tui"
)

type recordingHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}

func (h *recordingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordingHandler) WithGroup(string) slog.Handler      { return h }

func (h *recordingHandler) snapshot() []slog.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]slog.Record(nil), h.records...)
}

func captureSlogRecords(t *testing.T) *recordingHandler {
	t.Helper()
	h := &recordingHandler{}
	previous := slog.Default()
	slog.SetDefault(slog.New(h))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return h
}

func assertWarningRecord(t *testing.T, records []slog.Record, wantMessage string, wantErr error) {
	t.Helper()
	if len(records) != 1 {
		t.Fatalf("log records = %d (%+v), want exactly one", len(records), records)
	}
	rec := records[0]
	if rec.Level != slog.LevelWarn {
		t.Errorf("log level = %v, want %v", rec.Level, slog.LevelWarn)
	}
	if rec.Message != wantMessage {
		t.Errorf("log message = %q, want %q", rec.Message, wantMessage)
	}
	var gotErr error
	rec.Attrs(func(a slog.Attr) bool {
		if a.Key == "error" {
			gotErr, _ = a.Value.Any().(error)
			return false
		}
		return true
	})
	if !errors.Is(gotErr, wantErr) {
		t.Errorf("log error attribute = %v, want %v", gotErr, wantErr)
	}
}

func TestEnsureProjectTrustLogsDialogWarningAfterFlowReturns(t *testing.T) {
	withProjectTrustSeams(t)
	logs := captureSlogRecords(t)
	isInteractiveTerminal = func() bool { return true }
	inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
		return config.ProjectInspection{ProjectRoot: "/proj"}, nil
	}
	const warnMessage = "dialog preferences unavailable, using defaults"
	sentinel := errors.New("prefs unreadable")
	runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, _ tui.TrustFlowOptions) (tui.TrustChoice, error) {
		if dio.Warn == nil {
			t.Fatal("DialogIO.Warn = nil, want warning callback")
		}
		dio.Warn(warnMessage, sentinel)
		if got := len(logs.snapshot()); got != 0 {
			t.Fatalf("log records during trust flow = %d, want 0 before the flow returns", got)
		}
		return tui.TrustSession, nil
	}

	var stderr bytes.Buffer
	cmd := newTrustTestCommand(&stderr)
	flags := &cliFlags{}
	if err := ensureProjectTrust(cmd, flags); err != nil {
		t.Fatalf("ensureProjectTrust() error = %v", err)
	}
	assertWarningRecord(t, logs.snapshot(), warnMessage, sentinel)
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty when the flow only calls DialogIO.Warn", stderr.String())
	}

	if err := ensureProjectTrust(cmd, flags); err != nil {
		t.Fatalf("second ensureProjectTrust() error = %v", err)
	}
	assertWarningRecord(t, logs.snapshot(), warnMessage, sentinel)
}

func TestEnsureProjectTrustLogsDialogWarningOnFailure(t *testing.T) {
	const warnMessage = "dialog preferences unavailable, using defaults"
	sentinel := errors.New("prefs unreadable")
	flowErr := errors.New("trust flow failed")

	tests := []struct {
		name        string
		interactive bool
		flowChoice  tui.TrustChoice
		flowErr     error
		wantErr     error
	}{
		{
			name:        "flow error",
			interactive: true,
			flowChoice:  tui.TrustDeny,
			flowErr:     flowErr,
			wantErr:     flowErr,
		},
		{
			name:        "resolution error",
			interactive: false,
			flowChoice:  tui.TrustDeny,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withProjectTrustSeams(t)
			logs := captureSlogRecords(t)
			isInteractiveTerminal = func() bool { return tc.interactive }
			inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
				return config.ProjectInspection{ProjectRoot: "/proj"}, nil
			}
			runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, _ tui.TrustFlowOptions) (tui.TrustChoice, error) {
				dio.Warn(warnMessage, sentinel)
				if got := len(logs.snapshot()); got != 0 {
					t.Fatalf("log records during trust flow = %d, want 0 before the flow returns", got)
				}
				return tc.flowChoice, tc.flowErr
			}

			var stderr bytes.Buffer
			cmd := newTrustTestCommand(&stderr)
			if err := ensureProjectTrust(cmd, &cliFlags{}); err == nil {
				t.Fatal("ensureProjectTrust() error = nil, want failure")
			} else if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("ensureProjectTrust() error = %v, want %v", err, tc.wantErr)
			}
			assertWarningRecord(t, logs.snapshot(), warnMessage, sentinel)
		})
	}
}

func TestLoadCLIConfigLogsDialogWarningBeforeNonRuntimeFailure(t *testing.T) {
	withProjectTrustSeams(t)
	t.Setenv("HOME", t.TempDir())
	logs := captureSlogRecords(t)
	isInteractiveTerminal = func() bool { return true }
	inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
		return config.ProjectInspection{ProjectRoot: "/proj"}, nil
	}
	const warnMessage = "dialog palette unavailable, using defaults"
	sentinel := errors.New("bad palette")
	runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, _ tui.TrustFlowOptions) (tui.TrustChoice, error) {
		dio.Warn(warnMessage, sentinel)
		if got := len(logs.snapshot()); got != 0 {
			t.Fatalf("log records during trust flow = %d, want 0 before the flow returns", got)
		}
		return tui.TrustSession, nil
	}

	var stderr bytes.Buffer
	cmd := newTrustTestCommand(&stderr)
	flags := &cliFlags{set: []string{"not-an-assignment"}}
	if _, err := loadCLIConfig(cmd, flags, config.CLIOverrides{}); err == nil {
		t.Fatal("loadCLIConfig() error = nil, want invalid --set failure")
	}
	assertWarningRecord(t, logs.snapshot(), warnMessage, sentinel)
}
