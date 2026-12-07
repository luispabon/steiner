package usagestats

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// gateLocker blocks lock until release is closed and counts acquisitions, so a
// test can hold the store lock and see how many writes the writer attempted.
type gateLocker struct {
	acquired chan struct{}
	release  chan struct{}

	mu        sync.Mutex
	locks     int
	releaseOn sync.Once
}

func newGateLocker() *gateLocker {
	return &gateLocker{acquired: make(chan struct{}, 16), release: make(chan struct{})}
}

func (l *gateLocker) lock(uintptr, string) error {
	l.mu.Lock()
	l.locks++
	l.mu.Unlock()
	l.acquired <- struct{}{}
	<-l.release
	return nil
}

func (l *gateLocker) unlock(uintptr, string) error { return nil }

func (l *gateLocker) unlockAll() {
	l.releaseOn.Do(func() { close(l.release) })
}

func (l *gateLocker) lockCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.locks
}

func waitAcquired(t *testing.T, l *gateLocker) {
	t.Helper()
	select {
	case <-l.acquired:
	case <-time.After(5 * time.Second):
		t.Fatal("writer never attempted the store write")
	}
}

func usageObservation(alias string) Observation {
	return Observation{
		ProviderAlias:    alias,
		ProviderType:     "openai",
		BackendModelID:   "m",
		PromptTokens:     10,
		CompletionTokens: 2,
		Source:           SourceParent,
		At:               baseTime,
	}
}

func usageKey(alias string) bucketKey {
	return bucketKey{
		providerAlias:  alias,
		providerType:   "openai",
		backendModelID: "m",
		hourUnix:       hourStart.Unix(),
		source:         SourceParent,
	}
}

// newLockedTestRecorder returns a recorder isolated to a temp store whose writer
// uses locker when non-nil. The locker is swapped before any Record, so the
// writer only reads it after the happens-before edge of the first queued delta.
func newLockedTestRecorder(t *testing.T, locker fileLocker) *Recorder {
	t.Helper()
	isolateTest(t)
	t.Setenv(TelemetryEnvVar, "")
	rec := newTestRecorder(t, fixedClock(baseTime))
	if locker != nil {
		rec.store.locker = locker
	}
	return rec
}

// drainRecorder drains rec and returns the Drain error. It touches no test
// state, so it is safe to call from a goroutine; the test goroutine asserts on
// the returned error.
func drainRecorder(rec *Recorder) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return rec.Drain(ctx)
}

// mustDrain drains rec and fails the test when Drain reports an error. Call it
// only from the test goroutine.
func mustDrain(t *testing.T, rec *Recorder) {
	t.Helper()
	if err := drainRecorder(rec); err != nil {
		t.Fatalf("Drain: %v", err)
	}
}

// TestRecordDoesNotWaitForHeldStoreLock proves recording never blocks on the
// cross-process store lock, and that an expiring Drain reports the block.
func TestRecordDoesNotWaitForHeldStoreLock(t *testing.T) {
	gate := newGateLocker()
	t.Cleanup(gate.unlockAll)
	rec := newLockedTestRecorder(t, gate)

	recorded := make(chan struct{})
	go func() {
		defer close(recorded)
		for range 3 {
			rec.Record(usageObservation("a"))
		}
	}()
	select {
	case <-recorded:
	case <-time.After(2 * time.Second):
		t.Fatal("Record waited on the held store lock")
	}
	waitAcquired(t, gate)

	drainCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := rec.Drain(drainCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Drain with the store lock held = %v, want context.DeadlineExceeded", err)
	}

	gate.unlockAll()
	mustDrain(t, rec)

	if b := rec.store.load()[usageKey("a")]; b == nil || b.Requests != 3 {
		t.Fatalf("persisted bucket = %+v, want 3 requests", b)
	}
}

// TestWriterCoalescesQueuedDeltas proves deltas queued behind a held lock are
// summed into one follow-up write whose totals equal the individual deltas.
func TestWriterCoalescesQueuedDeltas(t *testing.T) {
	gate := newGateLocker()
	t.Cleanup(gate.unlockAll)
	rec := newLockedTestRecorder(t, gate)

	rec.Record(usageObservation("a"))
	waitAcquired(t, gate)

	// The writer is now blocked inside the first batch, so these deltas pile up
	// in one pending map for a single follow-up write.
	rec.Record(Observation{
		ProviderAlias:    "a",
		ProviderType:     "openai",
		BackendModelID:   "m",
		PromptTokens:     30,
		CacheReadTokens:  5,
		CompletionTokens: 1,
		At:               baseTime.Add(10 * time.Minute),
	})
	rec.Record(Observation{
		ProviderAlias:  "b",
		ProviderType:   "openai",
		BackendModelID: "m",
		PromptTokens:   7,
		Source:         SourceSubAgent,
		At:             nextHour,
	})

	gate.unlockAll()
	mustDrain(t, rec)

	if got := gate.lockCount(); got != 2 {
		t.Fatalf("store writes: got %d, want 2 (first batch blocked, the rest coalesced)", got)
	}
	stored := rec.store.load()
	a := stored[usageKey("a")]
	if a == nil {
		t.Fatal("bucket a was not persisted")
	}
	if a.Requests != 2 || a.InputTokens != 35 || a.CacheReadTokens != 5 || a.CompletionTokens != 3 {
		t.Errorf("bucket a = %+v, want {Requests:2 InputTokens:35 CacheReadTokens:5 CompletionTokens:3}", *a)
	}
	bKey := bucketKey{
		providerAlias:  "b",
		providerType:   "openai",
		backendModelID: "m",
		hourUnix:       nextHour.Unix(),
		source:         SourceSubAgent,
	}
	if b := stored[bKey]; b == nil || b.Requests != 1 || b.InputTokens != 7 {
		t.Fatalf("bucket b = %+v, want 1 request and 7 input tokens", b)
	}
}

// TestConcurrentRecordersOnOneStoreLoseNothing proves the additive flock merge
// keeps every delta when two recorder-owned stores write the same path at once.
func TestConcurrentRecordersOnOneStoreLoseNothing(t *testing.T) {
	isolateTest(t)
	t.Setenv(TelemetryEnvVar, "")
	path := filepath.Join(t.TempDir(), "cache-stats.json")
	oldPath := storePath
	storePath = func() string { return path }
	t.Cleanup(func() { storePath = oldPath })

	const (
		recorderCount = 2
		perRecorder   = 20
	)
	recs := make([]*Recorder, recorderCount)
	for i := range recs {
		recs[i] = newTestRecorder(t, fixedClock(baseTime))
	}

	var wg sync.WaitGroup
	for _, rec := range recs {
		wg.Add(1)
		go func(rec *Recorder) {
			defer wg.Done()
			for range perRecorder {
				rec.Record(usageObservation("a"))
			}
		}(rec)
	}
	wg.Wait()

	drainErrs := make([]error, len(recs))
	var drainWG sync.WaitGroup
	for i, rec := range recs {
		drainWG.Add(1)
		go func() {
			defer drainWG.Done()
			drainErrs[i] = drainRecorder(rec)
		}()
	}
	drainWG.Wait()
	for i, err := range drainErrs {
		if err != nil {
			t.Fatalf("drain recorder %d: %v", i, err)
		}
	}

	b := newStore(fixedClock(baseTime)).load()[usageKey("a")]
	if b == nil {
		t.Fatal("bucket a was not persisted")
	}
	if b.Requests != recorderCount*perRecorder {
		t.Errorf("Requests: got %d, want %d", b.Requests, recorderCount*perRecorder)
	}
	if b.InputTokens != recorderCount*perRecorder*10 {
		t.Errorf("InputTokens: got %d, want %d", b.InputTokens, recorderCount*perRecorder*10)
	}
}

// TestPersistWriteFailureIsLoggedAndDoesNotBlock proves a store write failure is
// logged by the writer and neither blocks Record nor hangs Drain: the failed
// batch gets its one retry, then Drain reports the drop.
func TestPersistWriteFailureIsLoggedAndDoesNotBlock(t *testing.T) {
	rec := newLockedTestRecorder(t, failingFileLocker{err: errAcquireDenied})
	logs := make(chan string, 4)
	rec.writer.logf = func(format string, args ...any) {
		select {
		case logs <- fmt.Sprintf(format, args...):
		default:
		}
	}

	rec.Record(usageObservation("a"))
	if err := drainRecorder(rec); !errors.Is(err, errRetryDropped) {
		t.Fatalf("Drain = %v, want errRetryDropped", err)
	}

	select {
	case msg := <-logs:
		if !strings.Contains(msg, "lock store file") {
			t.Fatalf("failure log = %q, want the store lock error", msg)
		}
	default:
		t.Fatal("write failure was not logged")
	}
	if _, err := os.Stat(rec.store.path); !os.IsNotExist(err) {
		t.Fatalf("store file written despite lock failure: %v", err)
	}
}

// passLocker is a fileLocker that always succeeds, for tests that only exercise
// the writer and not a real lock.
type passLocker struct{}

func (passLocker) lock(uintptr, string) error   { return nil }
func (passLocker) unlock(uintptr, string) error { return nil }

// scriptedLocker numbers its lock calls from 1. A call that fails returns an
// error without reaching base, so a test picks which store writes fail.
type scriptedLocker struct {
	base  fileLocker
	fails func(call int) bool

	mu    sync.Mutex
	calls int
}

func (l *scriptedLocker) lock(fd uintptr, dataPath string) error {
	l.mu.Lock()
	l.calls++
	call := l.calls
	l.mu.Unlock()
	if l.fails(call) {
		return errors.New("locking unavailable")
	}
	return l.base.lock(fd, dataPath)
}

func (l *scriptedLocker) unlock(fd uintptr, dataPath string) error {
	return l.base.unlock(fd, dataPath)
}

func (l *scriptedLocker) lockCalls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

// failFirstCall fails only the first lock call.
func failFirstCall(call int) bool { return call == 1 }

// captureWriterLogs routes rec's writer logs to the returned channel. Call it
// before the first Record, so the writer never reads logf while it is replaced.
func captureWriterLogs(rec *Recorder) <-chan string {
	logs := make(chan string, 16)
	rec.writer.logf = func(format string, args ...any) {
		select {
		case logs <- fmt.Sprintf(format, args...):
		default:
		}
	}
	return logs
}

// waitForLog returns once a logged message contains substr.
func waitForLog(t *testing.T, logs <-chan string, substr string) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case msg := <-logs:
			if strings.Contains(msg, substr) {
				return
			}
		case <-timeout:
			t.Fatalf("no log containing %q", substr)
		}
	}
}

// TestWriterRetriesFailedBatchOnNextAdd proves a failed batch is written again on
// the next add, ahead of that add's batch, and each delta reaches the store once.
func TestWriterRetriesFailedBatchOnNextAdd(t *testing.T) {
	locker := &scriptedLocker{base: passLocker{}, fails: failFirstCall}
	rec := newLockedTestRecorder(t, locker)
	logs := captureWriterLogs(rec)

	rec.Record(usageObservation("a"))
	waitForLog(t, logs, "retrying once")
	rec.Record(usageObservation("b"))
	mustDrain(t, rec)

	stored := rec.store.load()
	for _, alias := range []string{"a", "b"} {
		if b := stored[usageKey(alias)]; b == nil || b.Requests != 1 || b.InputTokens != 10 {
			t.Errorf("bucket %s = %+v, want 1 request and 10 input tokens", alias, b)
		}
	}
	// The failed write, the retry of a, then the batch holding b.
	if got := locker.lockCalls(); got != 3 {
		t.Errorf("store writes = %d, want 3", got)
	}
}

// TestDrainRetriesFailedBatchWithoutFurtherAdd proves Drain makes the final
// attempt for a batch that failed with no later add.
func TestDrainRetriesFailedBatchWithoutFurtherAdd(t *testing.T) {
	locker := &scriptedLocker{base: passLocker{}, fails: failFirstCall}
	rec := newLockedTestRecorder(t, locker)

	rec.Record(usageObservation("a"))
	mustDrain(t, rec)

	if b := rec.store.load()[usageKey("a")]; b == nil || b.Requests != 1 {
		t.Fatalf("bucket a = %+v, want the retried batch persisted", b)
	}
	if got := locker.lockCalls(); got != 2 {
		t.Errorf("store writes = %d, want 2", got)
	}
}

// TestPersistentFailureDropsBatchAfterOneRetry proves a batch is written at most
// twice, then dropped and logged, and that Drain reports the drop without waiting
// for its deadline.
func TestPersistentFailureDropsBatchAfterOneRetry(t *testing.T) {
	locker := &scriptedLocker{base: passLocker{}, fails: func(int) bool { return true }}
	rec := newLockedTestRecorder(t, locker)
	logs := captureWriterLogs(rec)

	rec.Record(usageObservation("a"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := rec.Drain(ctx); !errors.Is(err, errRetryDropped) {
		t.Fatalf("Drain = %v, want errRetryDropped", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Errorf("Drain took %v, want it to return well before its 5s deadline", elapsed)
	}
	if got := locker.lockCalls(); got != 2 {
		t.Errorf("store writes = %d, want 2 (first attempt and one retry)", got)
	}
	waitForLog(t, logs, "dropped 1 buckets after a failed retry")
	if _, err := os.Stat(rec.store.path); !os.IsNotExist(err) {
		t.Errorf("store file written despite failed writes: %v", err)
	}
}

// TestRetryKeepsConcurrentDeltasApart proves deltas recorded while a retry is in
// flight are neither lost nor merged into it: each delta is counted once.
func TestRetryKeepsConcurrentDeltasApart(t *testing.T) {
	gate := newGateLocker()
	t.Cleanup(gate.unlockAll)
	locker := &scriptedLocker{base: gate, fails: failFirstCall}
	rec := newLockedTestRecorder(t, locker)
	logs := captureWriterLogs(rec)

	rec.Record(usageObservation("a"))
	waitForLog(t, logs, "retrying once")
	rec.Record(usageObservation("b"))
	waitAcquired(t, gate) // the retry of a is now blocked on the store lock
	rec.Record(usageObservation("c"))
	gate.unlockAll()
	mustDrain(t, rec)

	stored := rec.store.load()
	for _, alias := range []string{"a", "b", "c"} {
		if b := stored[usageKey(alias)]; b == nil || b.Requests != 1 || b.InputTokens != 10 {
			t.Errorf("bucket %s = %+v, want 1 request and 10 input tokens", alias, b)
		}
	}
}

// TestRetryNeverOverwritesCorruptStore proves a corrupt store fails both attempts
// closed: the retry drops the batch and the unreadable file stays byte-for-byte.
func TestRetryNeverOverwritesCorruptStore(t *testing.T) {
	rec := newLockedTestRecorder(t, passLocker{})
	const corrupt = "{not json"
	if err := os.MkdirAll(filepath.Dir(rec.store.path), 0o700); err != nil {
		t.Fatalf("create store dir: %v", err)
	}
	if err := os.WriteFile(rec.store.path, []byte(corrupt), 0o600); err != nil {
		t.Fatalf("write corrupt store: %v", err)
	}

	rec.Record(usageObservation("a"))
	if err := drainRecorder(rec); !errors.Is(err, errRetryDropped) {
		t.Fatalf("Drain = %v, want errRetryDropped", err)
	}
	got, err := os.ReadFile(rec.store.path)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	if string(got) != corrupt {
		t.Errorf("corrupt store was rewritten to %q", got)
	}
}

// TestCloseDropsRetryBatch proves Close drops and logs a batch parked for retry
// without making another attempt.
func TestCloseDropsRetryBatch(t *testing.T) {
	locker := &scriptedLocker{base: passLocker{}, fails: func(int) bool { return true }}
	rec := newLockedTestRecorder(t, locker)
	logs := captureWriterLogs(rec)

	rec.Record(usageObservation("a"))
	waitForLog(t, logs, "retrying once")
	rec.Close()
	select {
	case <-rec.writer.done:
	case <-time.After(5 * time.Second):
		t.Fatal("writer goroutine did not exit after Close")
	}

	waitForLog(t, logs, "dropped 1 retry buckets")
	if got := locker.lockCalls(); got != 1 {
		t.Errorf("store writes = %d, want 1: Close must not retry the parked batch", got)
	}
}

// TestCloseWakesDrainAndStopsWrites proves Close releases a waiting Drain, drops
// further deltas instead of writing them, stops the goroutine, and is
// idempotent.
func TestCloseWakesDrainAndStopsWrites(t *testing.T) {
	gate := newGateLocker()
	t.Cleanup(gate.unlockAll)
	rec := newLockedTestRecorder(t, gate)
	logs := make(chan string, 8)
	rec.writer.logf = func(format string, args ...any) {
		select {
		case logs <- fmt.Sprintf(format, args...):
		default:
		}
	}

	rec.Record(usageObservation("a"))
	waitAcquired(t, gate)

	// While the writer is blocked mid-write, Drain cannot return: the write is in
	// flight, the writer has not stopped, and the context deadline is far away.
	// Spin until the goroutine has had a chance to enter that wait, asserting on
	// every pass that it has not returned early.
	drained := make(chan error, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	go func() { drained <- rec.Drain(ctx) }()
	for range 50 {
		select {
		case err := <-drained:
			t.Fatalf("Drain returned before Close while a write was in flight: %v", err)
		default:
		}
		time.Sleep(time.Millisecond)
	}

	rec.Close()

	select {
	case err := <-drained:
		if err != nil {
			t.Fatalf("Drain after Close = %v, want nil: Close must wake it, not the 10s deadline", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Close did not wake the waiting Drain")
	}

	rec.Record(usageObservation("b"))
	select {
	case msg := <-logs:
		if !strings.Contains(msg, "persistence writer closed") {
			t.Fatalf("drop log = %q, want a writer-closed warning", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("delta recorded after Close was not logged as dropped")
	}
	if got := gate.lockCount(); got != 1 {
		t.Fatalf("store writes after Close: got %d, want 1", got)
	}

	gate.unlockAll()
	select {
	case <-rec.writer.done:
	case <-time.After(5 * time.Second):
		t.Fatal("writer goroutine did not exit after Close")
	}

	rec.Close()
	if err := rec.Drain(context.Background()); err != nil {
		t.Fatalf("Drain after Close: %v", err)
	}
}

// TestCloseDropsPendingDeltas proves a Close during a write abandons the deltas
// that are still pending, logs the drop, and leaves them out of the store.
func TestCloseDropsPendingDeltas(t *testing.T) {
	gate := newGateLocker()
	t.Cleanup(gate.unlockAll)
	rec := newLockedTestRecorder(t, gate)
	logs := make(chan string, 8)
	rec.writer.logf = func(format string, args ...any) {
		select {
		case logs <- fmt.Sprintf(format, args...):
		default:
		}
	}

	rec.Record(usageObservation("a"))
	waitAcquired(t, gate)
	// The first delta is already claimed and in flight; this one is still pending
	// when Close runs.
	rec.Record(usageObservation("b"))

	rec.Close()
	gate.unlockAll()

	select {
	case <-rec.writer.done:
	case <-time.After(5 * time.Second):
		t.Fatal("writer goroutine did not exit after Close")
	}

	// Both observations must hold, so assert on each independently: a missing
	// log line must not hide a store that still holds the abandoned delta.
	dropped := false
	for {
		select {
		case msg := <-logs:
			if strings.Contains(msg, "dropped 1 pending buckets") {
				dropped = true
			}
			continue
		default:
		}
		break
	}

	stored := rec.store.load()
	if b := stored[usageKey("a")]; b == nil || b.Requests != 1 {
		t.Errorf("in-flight bucket a = %+v, want 1 persisted request", b)
	}
	if b := stored[usageKey("b")]; b != nil {
		t.Errorf("pending bucket b = %+v, want it dropped by Close", b)
	}
	if !dropped {
		t.Error("Close did not log the pending delta drop")
	}
}
