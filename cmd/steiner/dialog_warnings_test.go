package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tui"
)

func TestEnsureProjectTrustBuffersDialogWarnings(t *testing.T) {
	withProjectTrustSeams(t)
	isInteractiveTerminal = func() bool { return true }
	inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
		return config.ProjectInspection{ProjectRoot: "/proj"}, nil
	}
	sentinel := errors.New("prefs unreadable")
	runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, _ tui.TrustFlowOptions) (tui.TrustChoice, error) {
		if dio.Warn == nil {
			t.Fatal("DialogIO.Warn = nil, want warning callback")
		}
		dio.Warn("dialog preferences unavailable, using defaults", sentinel)
		return tui.TrustSession, nil
	}

	var stderr bytes.Buffer
	cmd := newTrustTestCommand(&stderr)
	flags := &cliFlags{}
	if err := ensureProjectTrust(cmd, flags); err != nil {
		t.Fatalf("ensureProjectTrust() error = %v", err)
	}
	if len(flags.dialogWarnings) != 1 {
		t.Fatalf("dialogWarnings = %+v, want one buffered warning", flags.dialogWarnings)
	}
	if flags.dialogWarnings[0].message != "dialog preferences unavailable, using defaults" {
		t.Errorf("warning message = %q, want prefs fallback message", flags.dialogWarnings[0].message)
	}
	if !errors.Is(flags.dialogWarnings[0].err, sentinel) {
		t.Errorf("warning err = %v, want wrapping %v", flags.dialogWarnings[0].err, sentinel)
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty when the flow only calls DialogIO.Warn", stderr.String())
	}
}

func captureWarnLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buf
}

func TestFlushDialogWarningsLogsOnceAndClears(t *testing.T) {
	buf := captureWarnLogger(t)
	sentinel := errors.New("prefs unreadable")
	flags := &cliFlags{dialogWarnings: []dialogWarning{
		{message: "dialog preferences unavailable, using defaults", err: sentinel},
	}}

	flushDialogWarnings(flags, true)
	if len(flags.dialogWarnings) != 0 {
		t.Errorf("dialogWarnings = %+v, want cleared after flush", flags.dialogWarnings)
	}
	out := buf.String()
	if !strings.Contains(out, "level=WARN") {
		t.Errorf("log output = %q, want a WARN record", out)
	}
	if !strings.Contains(out, "dialog preferences unavailable, using defaults") {
		t.Errorf("log output = %q, want the warning message", out)
	}
	if !strings.Contains(out, "prefs unreadable") {
		t.Errorf("log output = %q, want the error attribute", out)
	}

	flushDialogWarnings(flags, true)
	if got := strings.Count(buf.String(), "dialog preferences unavailable, using defaults"); got != 1 {
		t.Errorf("warning logged %d times, want once", got)
	}
}

func TestFlushDialogWarningsDropsWhenCallerOwnsLogging(t *testing.T) {
	buf := captureWarnLogger(t)
	flags := &cliFlags{dialogWarnings: []dialogWarning{
		{message: "dialog preferences unavailable, using defaults", err: errors.New("prefs unreadable")},
	}}

	flushDialogWarnings(flags, false)
	if len(flags.dialogWarnings) != 0 {
		t.Errorf("dialogWarnings = %+v, want cleared when caller owns logging", flags.dialogWarnings)
	}
	if buf.Len() != 0 {
		t.Errorf("log output = %q, want none when caller owns logging", buf.String())
	}
}
