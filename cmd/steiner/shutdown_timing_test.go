package main

import (
	"log/slog"
	"slices"
	"testing"
	"time"
)

// recordAttrs flattens one slog record's attributes for assertions.
func recordAttrs(rec slog.Record) map[string]any {
	attrs := make(map[string]any, rec.NumAttrs())
	rec.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.Any()
		return true
	})
	return attrs
}

// stepRecordKeys renders records as "<message>|<step>" so a test can assert the
// logged start/done order.
func stepRecordKeys(records []slog.Record) []string {
	keys := make([]string, 0, len(records))
	for _, rec := range records {
		step, _ := recordAttrs(rec)["step"].(string)
		keys = append(keys, rec.Message+"|"+step)
	}
	return keys
}

func restoreSlowShutdownStep(t *testing.T, threshold time.Duration) {
	t.Helper()
	previous := slowShutdownStep
	slowShutdownStep = threshold
	t.Cleanup(func() { slowShutdownStep = previous })
}

func TestRunQuitSequenceLogsTimedStages(t *testing.T) {
	logs := captureSlogRecords(t)
	noop := func() {}
	runQuitSequence(quitSequence{
		cancelBackground:   noop,
		shutdownDelegation: noop,
		awaitRuns:          noop,
		closeSession:       noop,
		prune:              noop,
		farewell:           noop,
		closeRuntime:       noop,
	})

	want := []string{
		"shutdown step start|cancelBackground", "shutdown step done|cancelBackground",
		"shutdown step start|shutdownDelegation", "shutdown step done|shutdownDelegation",
		"shutdown step start|awaitRuns", "shutdown step done|awaitRuns",
		"shutdown step start|closeSession", "shutdown step done|closeSession",
		"shutdown step start|prune", "shutdown step done|prune",
		"shutdown step start|farewell", "shutdown step done|farewell",
		"shutdown step start|closeRuntime", "shutdown step done|closeRuntime",
		"shutdown complete|",
	}
	if got := stepRecordKeys(logs.snapshot()); !slices.Equal(got, want) {
		t.Fatalf("quit sequence log = %v, want %v", got, want)
	}
}

func TestTimeStepWarnsOnlyWhenStepIsSlow(t *testing.T) {
	const stepWork = 2 * time.Millisecond
	tests := []struct {
		name      string
		threshold time.Duration
		wantWarn  bool
	}{
		{name: "at or above threshold warns", threshold: time.Nanosecond, wantWarn: true},
		{name: "below threshold stays quiet", threshold: time.Hour},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureSlogRecords(t)
			restoreSlowShutdownStep(t, tc.threshold)

			elapsed := timeStep("sandbox", func() { time.Sleep(stepWork) })
			if elapsed < stepWork {
				t.Errorf("timeStep() elapsed = %v, want at least %v", elapsed, stepWork)
			}

			var warns []slog.Record
			for _, rec := range logs.snapshot() {
				if rec.Level == slog.LevelWarn && rec.Message == "slow shutdown step" {
					warns = append(warns, rec)
				}
			}
			if !tc.wantWarn {
				if len(warns) != 0 {
					t.Fatalf("slow step warnings = %d, want 0", len(warns))
				}
				return
			}
			if len(warns) != 1 {
				t.Fatalf("slow step warnings = %d, want 1", len(warns))
			}
			attrs := recordAttrs(warns[0])
			if attrs["step"] != "sandbox" {
				t.Errorf("warning step = %v, want sandbox", attrs["step"])
			}
			if d, ok := attrs["elapsed"].(time.Duration); !ok || d < stepWork {
				t.Errorf("warning elapsed = %v, want at least %v", attrs["elapsed"], stepWork)
			}
		})
	}
}

func TestShutdownRecorderNamesSlowestStep(t *testing.T) {
	const slowWork = 2 * time.Millisecond
	logs := captureSlogRecords(t)
	restoreSlowShutdownStep(t, time.Hour)

	rec := &shutdownRecorder{}
	rec.run("fast", func() {})
	rec.run("slow", func() { time.Sleep(slowWork) })
	rec.complete()

	records := logs.snapshot()
	if len(records) == 0 {
		t.Fatal("no shutdown log records")
	}
	last := records[len(records)-1]
	if last.Message != "shutdown complete" {
		t.Fatalf("last record message = %q, want shutdown complete", last.Message)
	}
	attrs := recordAttrs(last)
	if attrs["slowest_step"] != "slow" {
		t.Errorf("slowest_step = %v, want slow", attrs["slowest_step"])
	}
	slowest, ok := attrs["slowest_elapsed"].(time.Duration)
	if !ok || slowest < slowWork {
		t.Errorf("slowest_elapsed = %v, want at least %v", attrs["slowest_elapsed"], slowWork)
	}
	total, ok := attrs["total"].(time.Duration)
	if !ok || total < slowest {
		t.Errorf("total = %v, want at least the slowest step %v", attrs["total"], slowest)
	}
}

func TestCloseRuntimeZeroRuntimeLogsEveryStep(t *testing.T) {
	logs := captureSlogRecords(t)
	closeRuntime(&cliRuntime{})

	want := []string{
		"shutdown step start|shutdownDelegation", "shutdown step done|shutdownDelegation",
		"shutdown step start|claudeSubPool", "shutdown step done|claudeSubPool",
		"shutdown step start|quotaDrain", "shutdown step done|quotaDrain",
		"shutdown step start|usageDrain", "shutdown step done|usageDrain",
		"shutdown step start|imageStore", "shutdown step done|imageStore",
		"shutdown step start|lsp", "shutdown step done|lsp",
		"shutdown step start|mcp", "shutdown step done|mcp",
		"shutdown step start|sandbox", "shutdown step done|sandbox",
		"shutdown step start|delegationLogger", "shutdown step done|delegationLogger",
		"shutdown step start|streamErrorLog", "shutdown step done|streamErrorLog",
		"shutdown step start|diagnostics", "shutdown step done|diagnostics",
		"shutdown step start|closeFn", "shutdown step done|closeFn",
	}
	if got := stepRecordKeys(logs.snapshot()); !slices.Equal(got, want) {
		t.Fatalf("closeRuntime log = %v, want %v", got, want)
	}
}
