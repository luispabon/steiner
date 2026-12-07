package usagestats

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// telemetryPath enables telemetry for the test and returns the JSONL path in a
// fresh temp dir, so nothing leaks into the user's state directory.
func telemetryPath(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	path := filepath.Join(t.TempDir(), "telemetry.jsonl")
	t.Setenv(TelemetryEnvVar, path)
	t.Setenv(TelemetryRunEnvVar, "run-close")
	return path
}

// syncLogBuffer is a concurrency-safe slog sink, since a background goroutine
// logging through the shared default logger must not race the test's reads.
type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// assertClosedFile proves the descriptor, not just the pointer, was released.
// Stat on a closed *os.File fails on every platform, though the error differs:
// os.ErrClosed on Unix and an invalid-handle error on Windows.
func assertClosedFile(t *testing.T, f *os.File) {
	t.Helper()
	if _, err := f.Stat(); err == nil {
		t.Fatal("stat original telemetry file after close succeeded, want a closed-handle error")
	}
}

func TestTelemetryCloseIsNilSafeAndRepeatable(t *testing.T) {
	path := telemetryPath(t)
	tel := newTelemetryFromEnv()
	if tel == nil {
		t.Fatal("telemetry disabled, want enabled")
	}
	tel.record(Observation{PromptTokens: 1}, time.Now(), 0, 0, false)
	orig := tel.file

	if err := tel.close(); err != nil {
		t.Fatalf("first close: %v", err)
	}
	if err := tel.close(); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
	var nilTel *telemetry
	if err := nilTel.close(); err != nil {
		t.Fatalf("nil telemetry close: %v", err)
	}
	assertClosedFile(t, orig)

	// Removing an open file succeeds on Unix, so this only proves handle
	// release on Windows, where it fails with a sharing violation.
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove telemetry file after close: %v", err)
	}
}

func TestTelemetryRecordAfterCloseWritesNothing(t *testing.T) {
	path := telemetryPath(t)
	tel := newTelemetryFromEnv()
	if tel == nil {
		t.Fatal("telemetry disabled, want enabled")
	}
	tel.record(Observation{PromptTokens: 1}, time.Now(), 0, 0, false)
	if err := tel.close(); err != nil {
		t.Fatalf("close telemetry: %v", err)
	}

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read telemetry file: %v", err)
	}
	tel.record(Observation{PromptTokens: 2}, time.Now(), 0, 0, false)
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read telemetry file after post-close record: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("post-close record changed telemetry file: before = %q, after = %q", before, after)
	}
}

// TestTelemetryRecordAfterCloseWarnsOnce covers the only signal a producer has
// that its line was dropped: one warning per closed writer under concurrent
// dropers, and none at all from disabled (nil) telemetry.
func TestTelemetryRecordAfterCloseWarnsOnce(t *testing.T) {
	path := telemetryPath(t)
	logs := &syncLogBuffer{}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })

	tel := newTelemetryFromEnv()
	if tel == nil {
		t.Fatal("telemetry disabled, want enabled")
	}
	tel.record(Observation{PromptTokens: 1}, time.Now(), 0, 0, false)
	if err := tel.close(); err != nil {
		t.Fatalf("close telemetry: %v", err)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 5; i++ {
				tel.record(Observation{PromptTokens: 2}, time.Now(), 0, 0, false)
			}
		}()
	}
	wg.Wait()
	var nilTel *telemetry
	nilTel.record(Observation{PromptTokens: 3}, time.Now(), 0, 0, false)

	const warning = "drop usage telemetry record after close"
	if got := strings.Count(logs.String(), warning); got != 1 {
		t.Errorf("post-close warning count = %d, want 1; logs:\n%s", got, logs.String())
	}
	if lines := readTelemetryLines(t, path); len(lines) != 1 {
		t.Errorf("telemetry lines = %d, want 1 (pre-close only)", len(lines))
	}
}

// TestRecorderCloseReleasesTelemetryFile proves Recorder.Close reaches the
// telemetry close on every platform: the original descriptor rejects Stat, a
// post-close Record appends nothing, and removing the file works on Windows.
func TestRecorderCloseReleasesTelemetryFile(t *testing.T) {
	path := telemetryPath(t)
	rec := New(nil)
	t.Cleanup(rec.Close)
	rec.Record(Observation{ProviderAlias: "p", PromptTokens: 10})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := rec.Drain(ctx); err != nil {
		t.Fatalf("drain usage stats recorder: %v", err)
	}
	orig := rec.telemetry.file

	rec.Close()
	rec.Close() // Idempotent: the telemetry file is already closed.
	assertClosedFile(t, orig)

	if lines := readTelemetryLines(t, path); len(lines) != 1 {
		t.Fatalf("telemetry lines after Close = %d, want 1", len(lines))
	}
	rec.Record(Observation{ProviderAlias: "p", PromptTokens: 20})
	if lines := readTelemetryLines(t, path); len(lines) != 1 {
		t.Errorf("post-close Record wrote telemetry: lines = %d, want 1", len(lines))
	}

	if err := os.Remove(path); err != nil {
		t.Fatalf("remove telemetry file after Recorder.Close: %v", err)
	}
}

func TestRecorderCloseTelemetryOnlyRecorder(t *testing.T) {
	path := telemetryPath(t)
	tel := newTelemetryFromEnv()
	if tel == nil {
		t.Fatal("telemetry disabled, want enabled")
	}
	tel.record(Observation{PromptTokens: 1}, time.Now(), 0, 0, false)
	orig := tel.file

	// A Recorder whose store writer was never created still closes telemetry.
	rec := &Recorder{telemetry: tel}
	rec.Close()
	rec.Close()

	assertClosedFile(t, orig)
	tel.mu.Lock()
	closed := tel.file == nil
	tel.mu.Unlock()
	if !closed {
		t.Error("telemetry file still set after telemetry-only Recorder.Close")
	}
	tel.record(Observation{PromptTokens: 2}, time.Now(), 0, 0, false)
	if lines := readTelemetryLines(t, path); len(lines) != 1 {
		t.Errorf("telemetry lines after Close = %d, want 1", len(lines))
	}

	if err := os.Remove(path); err != nil {
		t.Fatalf("remove telemetry file after telemetry-only Recorder.Close: %v", err)
	}
}

func TestRecorderCloseNilRecorder(t *testing.T) {
	t.Parallel()
	var rec *Recorder
	rec.Close()
}

// TestTelemetryRecordAndCloseConcurrency deterministically lands one record per
// goroutine before Close, so the seq assertions cover real concurrent appends
// serialized with the close rather than a single seed line. The survivors must
// stay contiguous from seq 1, and the original descriptor must be closed.
func TestTelemetryRecordAndCloseConcurrency(t *testing.T) {
	path := telemetryPath(t)
	tel := newTelemetryFromEnv()
	if tel == nil {
		t.Fatal("telemetry disabled, want enabled")
	}
	orig := tel.file

	const goroutines = 8
	const perGoroutine = 50
	var wg sync.WaitGroup
	started := make(chan struct{}, goroutines)
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tel.record(Observation{Source: SourceParent}, time.Now(), 0, 0, false)
			started <- struct{}{}
			for i := 1; i < perGoroutine; i++ {
				tel.record(Observation{Source: SourceParent}, time.Now(), 0, 0, false)
			}
		}()
	}
	for g := 0; g < goroutines; g++ {
		<-started
	}
	if err := tel.close(); err != nil {
		t.Fatalf("close telemetry during records: %v", err)
	}
	wg.Wait()
	if err := tel.close(); err != nil {
		t.Fatalf("repeated close: %v", err)
	}
	var nilTel *telemetry
	if err := nilTel.close(); err != nil {
		t.Fatalf("nil telemetry close: %v", err)
	}
	assertClosedFile(t, orig)

	// Every line written before the close must still parse as complete JSON.
	lines := readTelemetryLines(t, path)
	if got, limit := len(lines), goroutines*perGoroutine; got < goroutines || got > limit {
		t.Fatalf("telemetry lines = %d, want %d to %d", got, goroutines, limit)
	}
	for i, line := range lines {
		if line.Seq != int64(i+1) {
			t.Fatalf("line %d has seq %d, want %d", i, line.Seq, i+1)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove telemetry file after concurrent close: %v", err)
	}
}
