package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/evt"
)

func TestSandboxTmpWarningHandlerEmitsSessionHealthWarning(t *testing.T) {
	var events []evt.Event
	handler := sandboxTmpWarningHandler(evt.SinkFunc(func(event evt.Event) {
		events = append(events, event)
	}))

	handler("sandbox /tmp was lost")

	if len(events) != 1 {
		t.Fatalf("events = %#v, want one session_health diagnostic", events)
	}
	if events[0].Type != evt.EventTypeContextDiagnostics {
		t.Errorf("event type = %q, want %q", events[0].Type, evt.EventTypeContextDiagnostics)
	}
	payload, ok := events[0].Payload.(evt.ContextSessionHealthEvent)
	if !ok {
		t.Fatalf("payload = %T, want ContextSessionHealthEvent", events[0].Payload)
	}
	if got := evt.ContextDiagnosticKind(payload); got != "session_health" {
		t.Errorf("kind = %q, want session_health", got)
	}
	if payload.Scope != evt.SessionHealthScopeSandboxTmp {
		t.Errorf("scope = %q, want %q", payload.Scope, evt.SessionHealthScopeSandboxTmp)
	}
	if got := evt.ContextDiagnosticSeverity(payload); got != "warning" {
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
			runSandboxCacheCleanups(&startupLogger{w: &buf, enabled: true}, root, parent, "", tc.bindHostCache)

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

// TestRunSandboxCacheCleanupsRetiresLegacyCacheOnlyWhenHostCacheBound pins the
// bind_host_cache gate: the per-project private cache is retired only when the
// host cache is bound.
func TestRunSandboxCacheCleanupsRetiresLegacyCacheOnlyWhenHostCacheBound(t *testing.T) {
	tests := []struct {
		name          string
		bindHostCache bool
		wantRetired   bool
	}{
		{name: "host cache bound", bindHostCache: true, wantRetired: true},
		{name: "private cache", wantRetired: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			prevLogger := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(prevLogger) })

			root := t.TempDir()
			parent := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
			cacheDir := filepath.Join(root, ".steiner", "home", "cache")
			if err := os.MkdirAll(cacheDir, 0o755); err != nil {
				t.Fatalf("mkdir private cache: %v", err)
			}
			var buf bytes.Buffer
			runSandboxCacheCleanups(&startupLogger{w: &buf}, root, parent, "", tc.bindHostCache)

			if tc.wantRetired {
				waitForLegacyCacheGone(t, filepath.Dir(cacheDir), filepath.Base(cacheDir))
			}
			if _, err := os.Lstat(cacheDir); (err != nil) != tc.wantRetired {
				t.Errorf("private cache present = %v, want retired = %v", err == nil, tc.wantRetired)
			}
		})
	}
}

// waitForLegacyCacheGone waits out the background removal of the renamed cache
// so no goroutine is still deleting under the test directory when it ends.
func waitForLegacyCacheGone(t *testing.T, home, retired string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		entries, err := os.ReadDir(home)
		if err != nil {
			t.Fatalf("read sandbox home: %v", err)
		}
		gone := true
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), retired+".legacy-") {
				gone = false
			}
		}
		if gone {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("legacy sandbox cache under %s was not removed", home)
}
