package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/output"
)

func TestSandboxTmpWarningHandlerEmitsSessionHealthWarning(t *testing.T) {
	var events []output.Event
	handler := sandboxTmpWarningHandler(output.SinkFunc(func(event output.Event) {
		events = append(events, event)
	}))

	handler("sandbox /tmp was lost")

	if len(events) != 1 {
		t.Fatalf("events = %#v, want one session_health diagnostic", events)
	}
	if events[0].Type != output.EventTypeContextDiagnostics {
		t.Errorf("event type = %q, want %q", events[0].Type, output.EventTypeContextDiagnostics)
	}
	payload, ok := events[0].Payload.(output.ContextSessionHealthEvent)
	if !ok {
		t.Fatalf("payload = %T, want ContextSessionHealthEvent", events[0].Payload)
	}
	if got := output.ContextDiagnosticKind(payload); got != "session_health" {
		t.Errorf("kind = %q, want session_health", got)
	}
	if payload.Scope != output.SessionHealthScopeSandboxTmp {
		t.Errorf("scope = %q, want %q", payload.Scope, output.SessionHealthScopeSandboxTmp)
	}
	if got := output.ContextDiagnosticSeverity(payload); got != "warning" {
		t.Errorf("severity = %q, want warning", got)
	}
	if len(payload.Notes) != 1 || payload.Notes[0] != "sandbox /tmp was lost" {
		t.Errorf("notes = %#v, want the handler message", payload.Notes)
	}
}

func TestRunSandboxCacheCleanupsEmitsPendingThenStep(t *testing.T) {
	tests := []struct {
		name             string
		bindHostCache    bool
		wantDetail       string
		wantPruneSkipped string
	}{
		{name: "private cache", wantDetail: "up to date", wantPruneSkipped: "prune_skipped=false"},
		{name: "host cache bound", bindHostCache: true, wantDetail: "host cache bound", wantPruneSkipped: "prune_skipped=true"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			prevLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(prevLogger) })

			root := t.TempDir()
			parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
			if err := os.MkdirAll(parent, 0o755); err != nil {
				t.Fatalf("mkdir parent: %v", err)
			}
			var buf bytes.Buffer
			runSandboxCacheCleanups(&startupLogger{w: &buf, enabled: true}, root, parent, tc.bindHostCache)

			out := buf.String()
			if got := strings.Count(out, "Clearing caches"); got != 2 {
				t.Fatalf("output %q has %d \"Clearing caches\" lines, want 2", out, got)
			}
			pendingIdx := strings.Index(out, "\u2026")
			stepIdx := strings.Index(out, "\u2714")
			if pendingIdx < 0 {
				t.Fatalf("output %q missing the pending glyph", out)
			}
			if stepIdx < 0 {
				t.Fatalf("output %q missing the completed glyph", out)
			}
			if pendingIdx > stepIdx {
				t.Fatalf("pending glyph at %d, want before the completed glyph at %d: %q", pendingIdx, stepIdx, out)
			}
			if !strings.Contains(out, tc.wantDetail) {
				t.Errorf("output %q missing detail %q", out, tc.wantDetail)
			}
			logged := logs.String()
			for _, want := range []string{
				`msg="sandbox cache cleanup"`,
				"removed_files=0",
				"freed_bytes=0",
				"removed_tmp_dirs=0",
				tc.wantPruneSkipped,
			} {
				if !strings.Contains(logged, want) {
					t.Errorf("logs %q missing %q", logged, want)
				}
			}
		})
	}
}

func TestActiveSandboxNoticeOnlyForActiveStatus(t *testing.T) {
	const windowsNotice = "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows Docker access is not restricted on Windows."
	tests := []struct {
		name       string
		goos       string
		docker     bool
		status     string
		wantNotice string
	}{
		{name: "active Windows notice", goos: "windows", status: "active", wantNotice: windowsNotice},
		{name: "active Windows notice with docker restricted", goos: "windows", docker: true, status: "active", wantNotice: "sandbox active (Microsoft MXC). MXC documents required diagnostic events that exclude commands, paths and output; see docs/user/sandboxing.md#windows"},
		{name: "bypassed Windows status is empty", goos: "windows", status: "bypassed"},
		{name: "unavailable Windows status is empty", goos: "windows", status: "unavailable"},
		{name: "empty Windows status is empty", goos: "windows"},
		{name: "active Linux sandbox is empty", goos: "linux", status: "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := activeSandboxNotice(tt.goos, tt.docker, tt.status); got != tt.wantNotice {
				t.Errorf("activeSandboxNotice(%q, %v, %q) = %q, want %q", tt.goos, tt.docker, tt.status, got, tt.wantNotice)
			}
		})
	}
}
