package filesearch

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestIndexStaleWhileRevalidate keeps the previous complete snapshot visible
// while a refresh scans a new one, then swaps it in with a new Gen.
func TestIndexStaleWhileRevalidate(t *testing.T) {
	idx := NewIndex(t.TempDir())
	t.Cleanup(idx.Close)

	var calls atomic.Int32
	release := make(chan struct{})
	secondStarted := make(chan struct{})
	idx.scanFn = func(ctx context.Context, _ string, _ int, emit func([]string)) (scanSummary, error) {
		if calls.Add(1) == 1 {
			emit([]string{"old.go"})
			return scanSummary{}, nil
		}
		close(secondStarted)
		select {
		case <-release:
			emit([]string{"new.go"})
			return scanSummary{}, nil
		case <-ctx.Done():
			return scanSummary{}, ctx.Err()
		}
	}

	idx.Refresh()
	first := waitForIndex(t, idx)
	if got := pathsOf(first); !slices.Equal(got, []string{"old.go"}) {
		t.Fatalf("first snapshot = %v, want [old.go]", got)
	}
	oldGen := first.Gen

	idx.Refresh()
	<-secondStarted
	// A second Refresh while a scan runs must not start another scan.
	idx.Refresh()
	if got := calls.Load(); got != 2 {
		t.Fatalf("scan calls = %d, want 2", got)
	}

	stale := idx.Snapshot()
	if !stale.Scanning || stale.Gen != oldGen || !slices.Equal(pathsOf(stale), []string{"old.go"}) {
		t.Fatalf("stale snapshot = %+v, want old items under Gen %d", stale, oldGen)
	}

	close(release)
	final := waitForIndex(t, idx)
	if final.Gen == oldGen {
		t.Fatalf("Gen stayed %d after refresh", final.Gen)
	}
	if got := pathsOf(final); !slices.Equal(got, []string{"new.go"}) {
		t.Fatalf("refreshed snapshot = %v, want [new.go]", got)
	}
}

func TestIndexCloseStopsScan(t *testing.T) {
	idx := NewIndex(t.TempDir())
	started := make(chan struct{})
	idx.scanFn = func(ctx context.Context, _ string, _ int, _ func([]string)) (scanSummary, error) {
		close(started)
		<-ctx.Done()
		return scanSummary{}, ctx.Err()
	}

	idx.Refresh()
	<-started
	idx.Close()
	if _, ok := <-idx.Updates(); ok {
		t.Fatal("Updates channel still open after Close")
	}
	idx.Close()
	if snap := idx.Snapshot(); snap.Scanning {
		t.Fatalf("snapshot still scanning after Close: %+v", snap)
	}
	// A closed index ignores Refresh: no scan starts and no snapshot appears.
	before := idx.Snapshot()
	idx.Refresh()
	if after := idx.Snapshot(); after.Scanning || after.Gen != before.Gen || len(after.Items) != len(before.Items) {
		t.Fatalf("snapshot after Refresh on a closed index = %+v, want it unchanged from %+v", after, before)
	}
}

// TestIndexConcurrentSnapshotDuringStreaming exercises Snapshot callers against
// the append-only first scan; run under -race.
func TestIndexConcurrentSnapshotDuringStreaming(t *testing.T) {
	idx := NewIndex(t.TempDir())
	t.Cleanup(idx.Close)
	const batches, perBatch = 40, 50
	idx.scanFn = func(_ context.Context, _ string, _ int, emit func([]string)) (scanSummary, error) {
		for batch := 0; batch < batches; batch++ {
			paths := make([]string, perBatch)
			for i := range paths {
				paths[i] = fmt.Sprintf("batch%02d/file%02d.go", batch, i)
			}
			emit(paths)
			time.Sleep(time.Millisecond)
		}
		return scanSummary{}, nil
	}

	idx.Refresh()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				snap := idx.Snapshot()
				if snap.Scanning && snap.Gen != initialIndexGen {
					t.Errorf("streaming Gen = %d, want %d", snap.Gen, initialIndexGen)
				}
				for _, item := range snap.Items {
					if item.Path == "" {
						t.Error("streaming snapshot contains an empty path")
					}
				}
			}
		}()
	}

	final := waitForIndex(t, idx)
	close(stop)
	wg.Wait()

	if len(final.Items) != batches*perBatch {
		t.Fatalf("final snapshot has %d items, want %d", len(final.Items), batches*perBatch)
	}
	if paths := pathsOf(final); !slices.IsSorted(paths) {
		t.Fatalf("final snapshot is not sorted: %v", paths)
	}
}
