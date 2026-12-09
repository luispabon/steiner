package usagestats

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// failingFileLocker stands in for a locker whose lock reports err.
type failingFileLocker struct{ err error }

func (f failingFileLocker) lock(uintptr, string) error { return f.err }

func (failingFileLocker) unlock(uintptr, string) error { return nil }

// errAcquireDenied is a distinct acquisition failure, so the fail-closed tests
// do not confuse it with the unsupported-locking sentinel.
var errAcquireDenied = errors.New("open store lock file: access denied")

// TestStoreWriteFailsClosedWhenLockFails proves an unsupported lock and an
// ordinary acquisition error both abort the write instead of persisting
// unlocked and clobbering concurrent writers.
func TestStoreWriteFailsClosedWhenLockFails(t *testing.T) {
	tests := []struct {
		name    string
		lockErr error
	}{
		{name: "acquisition error", lockErr: errAcquireDenied},
		{name: "locking unsupported", lockErr: errLockingUnsupported},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "cache-stats.json")

			oldPath := storePath
			t.Cleanup(func() { storePath = oldPath })
			storePath = func() string { return path }

			s := newStore(newMockClock(time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)).Now)
			s.locker = failingFileLocker{err: tc.lockErr}

			err := s.writeBatch(map[bucketKey]*bucket{
				{providerAlias: "p", providerType: "openai", backendModelID: "m"}: {Requests: 1},
			})
			if err == nil {
				t.Fatal("write succeeded, want lock error")
			}
			if !strings.Contains(err.Error(), "lock store file") {
				t.Fatalf("write error = %v, want wrapped lock failure", err)
			}
			if !errors.Is(err, tc.lockErr) {
				t.Fatalf("write error = %v, want it to wrap %v", err, tc.lockErr)
			}
			if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
				t.Fatalf("store file written despite lock failure: %v", statErr)
			}
		})
	}
}

// TestRecorderDegradesWhenLockFails proves a locking failure is contained: the
// observation is dropped from persistence but recording does not fail the run.
// The locker is swapped before any Record, so the writer goroutine only reads it
// after the happens-before edge of the first queued delta.
func TestRecorderDegradesWhenLockFails(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(TelemetryEnvVar, "")

	recorder := newTestRecorder(t, nil)
	recorder.store.locker = failingFileLocker{err: errAcquireDenied}

	recorder.Record(Observation{ProviderAlias: "p", ProviderType: "openai", BackendModelID: "m", Source: SourceParent})

	// Persistence is asynchronous: wait for the queued delta before checking the
	// file, otherwise the assertion races the writer.
	drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// The failed write gets its one retry, which fails the same way and is dropped.
	if err := recorder.Drain(drainCtx); !errors.Is(err, errRetryDropped) {
		t.Fatalf("Drain = %v, want errRetryDropped", err)
	}

	if _, err := os.Stat(recorder.store.path); !os.IsNotExist(err) {
		t.Fatalf("store file written despite lock failure: %v", err)
	}
}
