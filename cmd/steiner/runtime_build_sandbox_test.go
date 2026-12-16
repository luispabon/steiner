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

func TestCacheCleanupDetail(t *testing.T) {
	tests := []struct {
		name           string
		removedFiles   int
		freed          int64
		removedTmpDirs int
		pruneSkipped   bool
		want           string
	}{
		{name: "files", removedFiles: 2, freed: 3 << 20, want: "2 files, 3.0 MiB freed"},
		{name: "singular file", removedFiles: 1, freed: 2048, want: "1 file, 2.0 KiB freed"},
		{name: "files and tmp dirs", removedFiles: 2, freed: 3 << 20, removedTmpDirs: 2, want: "2 files, 3.0 MiB freed, 2 tmp dirs removed"},
		{name: "singular tmp dir", removedTmpDirs: 1, want: "1 tmp dir removed"},
		{name: "up to date", want: "up to date"},
		{name: "host cache bound", pruneSkipped: true, want: "host cache bound"},
		{name: "host cache bound with tmp dir removed", removedTmpDirs: 1, pruneSkipped: true, want: "1 tmp dir removed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := cacheCleanupDetail(tc.removedFiles, tc.freed, tc.removedTmpDirs, tc.pruneSkipped); got != tc.want {
				t.Errorf("cacheCleanupDetail(%d, %d, %d, %t) = %q, want %q", tc.removedFiles, tc.freed, tc.removedTmpDirs, tc.pruneSkipped, got, tc.want)
			}
		})
	}
}

func TestFormatCacheBytes(t *testing.T) {
	tests := []struct {
		name string
		in   int64
		want string
	}{
		{name: "zero", in: 0, want: "0.0 KiB"},
		{name: "under one kib", in: 400, want: "0.4 KiB"},
		{name: "kib", in: 2048, want: "2.0 KiB"},
		{name: "just under one mib", in: (1 << 20) - 1024, want: "1023.0 KiB"},
		{name: "mib", in: 3 << 20, want: "3.0 MiB"},
		{name: "just under one gib", in: (1 << 30) - 1024*1024, want: "1023.0 MiB"},
		{name: "gib", in: 1 << 30, want: "1.0 GiB"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatCacheBytes(tc.in); got != tc.want {
				t.Errorf("formatCacheBytes(%d) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
