package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tui"
)

type recordingHandler struct {
	mu       sync.Mutex
	records  []slog.Record
	onHandle func()
}

func (h *recordingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordingHandler) Handle(_ context.Context, r slog.Record) error {
	if h.onHandle != nil {
		h.onHandle()
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.records = append(h.records, r.Clone())
	return nil
}

// callStackHasFunction reports whether fn is on the current goroutine's stack.
func callStackHasFunction(fn string) bool {
	var pcs [32]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, "."+fn) {
			return true
		}
		if !more {
			return false
		}
	}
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
			logs.onHandle = func() {
				if !callStackHasFunction("ensureProjectTrust") {
					t.Error("warning emitted outside ensureProjectTrust; want it emitted before the error returns")
				}
			}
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

func TestEnsureProjectTrustDefersDialogWarningForRuntime(t *testing.T) {
	withProjectTrustSeams(t)
	logs := captureSlogRecords(t)
	isInteractiveTerminal = func() bool { return true }
	inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
		return config.ProjectInspection{ProjectRoot: "/proj"}, nil
	}
	const warnMessage = "dialog preferences unavailable, using defaults"
	sentinel := errors.New("prefs unreadable")
	runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, _ tui.TrustFlowOptions) (tui.TrustChoice, error) {
		dio.Warn(warnMessage, sentinel)
		return tui.TrustSession, nil
	}

	var stderr bytes.Buffer
	cmd := newTrustTestCommand(&stderr)
	flags := &cliFlags{deferTrustWarnings: true}
	if err := ensureProjectTrust(cmd, flags); err != nil {
		t.Fatalf("ensureProjectTrust() error = %v", err)
	}
	if got := len(logs.snapshot()); got != 0 {
		t.Fatalf("log records before flush = %d, want deferred emission", got)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty while warnings are deferred", stderr.String())
	}
	if len(flags.dialogWarnings) != 1 {
		t.Fatalf("buffered warnings = %d, want 1", len(flags.dialogWarnings))
	}

	flushDialogWarnings(flags)
	assertWarningRecord(t, logs.snapshot(), warnMessage, sentinel)
	if len(flags.dialogWarnings) != 0 {
		t.Errorf("buffered warnings after flush = %d, want empty", len(flags.dialogWarnings))
	}

	flushDialogWarnings(flags)
	assertWarningRecord(t, logs.snapshot(), warnMessage, sentinel)
}

func TestBuildRuntimeCoreFlushesDeferredDialogWarningToConfiguredLogger(t *testing.T) {
	prepareRuntimeOptionsIsolation(t)
	withProjectTrustSeams(t)
	originalDefault := slog.Default()
	t.Cleanup(func() { slog.SetDefault(originalDefault) })
	isInteractiveTerminal = func() bool { return true }
	projectRoot := t.TempDir()
	inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
		return config.ProjectInspection{ProjectRoot: projectRoot}, nil
	}
	const warnMessage = "dialog preferences unavailable, using defaults"
	sentinel := errors.New("prefs unreadable")
	runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, _ tui.TrustFlowOptions) (tui.TrustChoice, error) {
		dio.Warn(warnMessage, sentinel)
		return tui.TrustSession, nil
	}

	cmd, stdout, stderr := newRuntimeOptionsCommand(t)
	logFile := filepath.Join(t.TempDir(), "session.log")
	flags := &cliFlags{logFile: logFile}
	rt, err := buildRuntimeFromOptions(context.Background(), cmd, flags, runtimeOptions{
		ProjectRoot:           projectRoot,
		WorkDir:               projectRoot,
		Events:                evt.NoopSink{},
		ConfigureGlobalLogger: true,
	})
	if err != nil {
		t.Fatalf("buildRuntimeFromOptions() error = %v", err)
	}
	closeRuntimeAndLog(&rt)

	data, err := os.ReadFile(output.SlogPath(logFile))
	if err != nil {
		t.Fatalf("read slog file: %v", err)
	}
	if got := strings.Count(string(data), warnMessage); got != 1 {
		t.Errorf("slog file warning count = %d, want exactly 1 in %q", got, data)
	}
	if !strings.Contains(string(data), `error="prefs unreadable"`) {
		t.Errorf("slog file = %q, want the error attribute", data)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("stdout/stderr = %q/%q, want empty with configured logging", stdout.String(), stderr.String())
	}
	if len(flags.dialogWarnings) != 0 {
		t.Errorf("buffered warnings after build = %d, want empty", len(flags.dialogWarnings))
	}
	if flags.deferTrustWarnings {
		t.Error("deferTrustWarnings = true after build, want false")
	}
}

func TestBuildRuntimeCoreFlushesDialogWarningOnPreLoggerFailure(t *testing.T) {
	tests := []struct {
		name         string
		configure    func(*cliFlags)
		wantErrPiece string
	}{
		{
			name: "config load failure",
			configure: func(flags *cliFlags) {
				flags.set = []string{"not-an-assignment"}
			},
			wantErrPiece: "invalid assignment",
		},
		{
			name: "model preflight failure",
			configure: func(flags *cliFlags) {
				flags.modelRequirement = requireOrchestratorModel
			},
			wantErrPiece: config.ErrNoModelConfigured.Error(),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prepareRuntimeOptionsIsolation(t)
			withProjectTrustSeams(t)
			logs := captureSlogRecords(t)
			isInteractiveTerminal = func() bool { return true }
			projectRoot := t.TempDir()
			inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
				return config.ProjectInspection{ProjectRoot: projectRoot}, nil
			}
			const warnMessage = "dialog preferences unavailable, using defaults"
			sentinel := errors.New("prefs unreadable")
			runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, _ tui.TrustFlowOptions) (tui.TrustChoice, error) {
				dio.Warn(warnMessage, sentinel)
				if got := len(logs.snapshot()); got != 0 {
					t.Fatalf("log records during trust flow = %d, want 0", got)
				}
				return tui.TrustSession, nil
			}

			cmd, stdout, stderr := newRuntimeOptionsCommand(t)
			flags := &cliFlags{logFile: filepath.Join(t.TempDir(), "session.log")}
			tc.configure(flags)
			_, err := buildRuntimeFromOptions(context.Background(), cmd, flags, runtimeOptions{
				ProjectRoot:           projectRoot,
				WorkDir:               projectRoot,
				Events:                evt.NoopSink{},
				ConfigureGlobalLogger: true,
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErrPiece) {
				t.Fatalf("buildRuntimeFromOptions() error = %v, want substring %q", err, tc.wantErrPiece)
			}
			assertWarningRecord(t, logs.snapshot(), warnMessage, sentinel)
			if stdout.Len() != 0 || stderr.Len() != 0 {
				t.Errorf("stdout/stderr = %q/%q, want empty", stdout.String(), stderr.String())
			}
			if len(flags.dialogWarnings) != 0 {
				t.Errorf("buffered warnings after failed build = %d, want empty", len(flags.dialogWarnings))
			}
			if flags.deferTrustWarnings {
				t.Error("deferTrustWarnings = true after failed build, want false")
			}
		})
	}
}

func TestBuildRuntimeCoreFlushesDialogWarningOnceBeforeLateBuildFailure(t *testing.T) {
	prepareRuntimeOptionsIsolation(t)
	withProjectTrustSeams(t)
	logs := captureSlogRecords(t)
	isInteractiveTerminal = func() bool { return true }
	projectRoot := t.TempDir()
	inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
		return config.ProjectInspection{ProjectRoot: projectRoot}, nil
	}
	const warnMessage = "dialog preferences unavailable, using defaults"
	sentinel := errors.New("prefs unreadable")
	runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, _ tui.TrustFlowOptions) (tui.TrustChoice, error) {
		dio.Warn(warnMessage, sentinel)
		if got := len(logs.snapshot()); got != 0 {
			t.Fatalf("log records during trust flow = %d, want 0", got)
		}
		return tui.TrustSession, nil
	}

	configPath := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, configPath, "mcp:\n  enabled: false\n")
	logFile := filepath.Join(t.TempDir(), "session.log")
	mustMkdirAll(t, delegation.LogPath(logFile))
	cmd, stdout, stderr := newRuntimeOptionsCommand(t)
	flags := &cliFlags{configPath: configPath, logFile: logFile}
	_, err := buildRuntimeFromOptions(context.Background(), cmd, flags, runtimeOptions{
		ProjectRoot:           projectRoot,
		WorkDir:               projectRoot,
		Events:                evt.NoopSink{},
		ConfigureGlobalLogger: true,
	})
	if err == nil || !strings.Contains(err.Error(), "open delegation log") {
		t.Fatalf("buildRuntimeFromOptions() error = %v, want delegation logger failure", err)
	}

	data, err := os.ReadFile(output.SlogPath(logFile))
	if err != nil {
		t.Fatalf("read slog file: %v", err)
	}
	if got := strings.Count(string(data), warnMessage); got != 1 {
		t.Errorf("slog file warning count = %d, want exactly 1 in %q", got, data)
	}
	if !strings.Contains(string(data), `error="prefs unreadable"`) {
		t.Errorf("slog file = %q, want the error attribute", data)
	}
	if got := len(logs.snapshot()); got != 0 {
		t.Errorf("previous logger records = %d, want 0 with configured logging", got)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Errorf("stdout/stderr = %q/%q, want empty", stdout.String(), stderr.String())
	}
	if len(flags.dialogWarnings) != 0 {
		t.Errorf("buffered warnings after failed build = %d, want empty", len(flags.dialogWarnings))
	}
	if flags.deferTrustWarnings {
		t.Error("deferTrustWarnings = true after failed build, want false")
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
