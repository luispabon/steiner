package usagestats

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
)

// errRetryDropped marks a batch dropped after its one retry failed. Drain
// reports it so shutdown can warn about the lost usage.
var errRetryDropped = errors.New("usage stats batch dropped after a failed retry")

// persistWriter coalesces usage deltas and writes them to the store on its own
// goroutine, so Recorder.Record never waits on the cross-process store lock.
// Every field of a delta is additive (request count and token sums), so pending
// deltas for one key are summed; the writer swaps the whole pending map for a
// fresh one and persists it with a single locked read, merge and atomic write.
// Under load that batches without a timer.
//
// A batch whose write fails moves to the retry slot, which is kept apart from
// pending. The next wake writes the retry batch alone before the pending
// batches, and a retry that fails again is dropped and logged. A failure does
// not signal wake, so a persistently failing store cannot spin the writer.
//
// The writer cannot cancel a store write blocked on the file lock: it stays
// blocked until the lock is released or the process exits. A drain that expires
// therefore abandons the wait while the writer may stay blocked, and the deltas
// still pending are lost, which the drain caller reports as a warning. Deltas
// keep being accepted while a drain runs: each one is queued normally, and only
// an expired deadline stops the wait. Close stops the writer; callers are
// expected to Drain first. Everything pending or awaiting retry at that moment
// is dropped.
type persistWriter struct {
	store *store
	logf  func(string, ...any)

	stop      chan struct{}
	done      chan struct{} // closed when run returns
	wake      chan struct{} // capacity one: work waits for the writer
	closeOnce sync.Once

	mu       sync.Mutex
	pending  map[bucketKey]*bucket
	retry    map[bucketKey]*bucket // failed batch awaiting its one retry; nil when none
	writing  bool                  // a claimed batch is being written
	stopped  bool                  // Close ran; new deltas are dropped
	dropped  int                   // buckets dropped after a failed retry
	progress chan struct{}         // closed and replaced when a claimed write finishes
}

// newPersistWriter starts the writer goroutine for store. A nil logf uses
// slog; the writer only calls logf outside its mutex.
func newPersistWriter(store *store, logf func(string, ...any)) *persistWriter {
	if logf == nil {
		logf = logPersist
	}
	w := &persistWriter{
		store:    store,
		logf:     logf,
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
		wake:     make(chan struct{}, 1),
		pending:  make(map[bucketKey]*bucket),
		progress: make(chan struct{}),
	}
	go w.run()
	return w
}

// logPersist is the default persistence logger.
func logPersist(format string, args ...any) {
	slog.Warn(fmt.Sprintf(format, args...))
}

// add sums delta into the pending batch for key without blocking on the store.
// A delta arriving after Close is dropped and logged after the writer mutex is
// released, so logging never happens under a lock.
func (w *persistWriter) add(key bucketKey, delta bucket) {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		w.logf("usage stats: dropped delta for %s/%s/%s hour %d: persistence writer closed",
			key.providerAlias, key.providerType, key.backendModelID, key.hourUnix)
		return
	}
	addDelta(w.pending, key, &delta)
	w.mu.Unlock()

	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// addDelta sums delta into the entry for key in m, creating the entry if needed.
func addDelta(m map[bucketKey]*bucket, key bucketKey, delta *bucket) {
	b, ok := m[key]
	if !ok {
		b = &bucket{}
		m[key] = b
	}
	b.Requests += delta.Requests
	b.InputTokens += delta.InputTokens
	b.CacheReadTokens += delta.CacheReadTokens
	b.CacheCreateTokens += delta.CacheCreateTokens
	b.CompletionTokens += delta.CompletionTokens
	b.ReasoningTokens += delta.ReasoningTokens
	b.CacheReportedRequests += delta.CacheReportedRequests
	b.CacheReportedInputTokens += delta.CacheReportedInputTokens
	b.CostMicroUSD += delta.CostMicroUSD
	b.ReportedCostRequests += delta.ReportedCostRequests
	b.UnpricedRequests += delta.UnpricedRequests
}

// mergeBatch sums every entry of src into dst.
func mergeBatch(dst, src map[bucketKey]*bucket) {
	for key, delta := range src {
		addDelta(dst, key, delta)
	}
}

// drain waits until every pending, retry and in-flight write has finished, until
// ctx ends, or until Close runs. A parked retry batch gets its final attempt from
// the writer, kicked here. Once idle, drain returns errRetryDropped wrapped with
// the bucket count if any batch was dropped since the writer started. A write
// cannot be cancelled, so an expired ctx abandons the wait while the writer may
// stay blocked on the store lock; the deltas still pending are then lost. Safe
// for concurrent and repeated use.
func (w *persistWriter) drain(ctx context.Context) error {
	for {
		w.mu.Lock()
		if w.stopped {
			w.mu.Unlock()
			return nil
		}
		if len(w.pending) == 0 && !w.writing {
			if w.retry == nil {
				dropped := w.dropped
				w.mu.Unlock()
				if dropped > 0 {
					return fmt.Errorf("%w: %d buckets", errRetryDropped, dropped)
				}
				return nil
			}
			// A token already queued covers the kick, so this never blocks.
			select {
			case w.wake <- struct{}{}:
			default:
			}
		}
		progress := w.progress
		w.mu.Unlock()
		select {
		case <-progress:
		case <-w.stop:
			return nil
		case <-ctx.Done():
			return fmt.Errorf("drain usage stats persistence: %w", ctx.Err())
		}
	}
}

// close stops the writer goroutine and wakes drainers waiting on it. Once close
// returns, no new write starts: a claim not yet taken sees stopped, and a write
// already in flight still finishes (or stays blocked on the store lock until the
// lock is released or the process exits). Deltas pending or awaiting retry at
// that moment are dropped and logged when the writer stops. Idempotent.
func (w *persistWriter) close() {
	w.closeOnce.Do(func() {
		w.mu.Lock()
		w.stopped = true
		w.mu.Unlock()
		close(w.stop)
	})
}

// run writes batches until Close runs, then closes done. Each wake gives the
// retry batch one attempt before the pending batches are written.
func (w *persistWriter) run() {
	defer close(w.done)
	for {
		select {
		case <-w.stop:
			w.abandon()
			return
		case <-w.wake:
		}
		if !w.writeRetry() {
			w.abandon()
			return
		}
		for {
			next := w.next()
			if next.stopped {
				w.abandon()
				return
			}
			if !next.claimed {
				break
			}
			w.flush(next.batch)
			w.finish()
		}
	}
}

// flush writes one claimed batch. A failed batch joins the retry slot for the
// next wake. It runs with no writer mutex held, so logging never happens under a
// lock.
func (w *persistWriter) flush(batch map[bucketKey]*bucket) {
	if err := w.store.writeBatch(batch); err != nil {
		w.mu.Lock()
		if w.retry == nil {
			w.retry = make(map[bucketKey]*bucket)
		}
		mergeBatch(w.retry, batch)
		w.mu.Unlock()
		w.logf("usage stats: persist %d buckets, retrying once: %v", len(batch), err)
	}
}

// writeRetry gives the retry batch its single attempt on this wake. A failure
// drops it. It returns false once Close has run.
func (w *persistWriter) writeRetry() bool {
	w.mu.Lock()
	if w.stopped {
		w.mu.Unlock()
		return false
	}
	batch := w.retry
	if batch == nil {
		w.mu.Unlock()
		return true
	}
	w.retry = nil
	w.writing = true
	w.mu.Unlock()

	if err := w.store.writeBatch(batch); err != nil {
		w.dropRetry(batch, err)
	}
	w.finish()
	return true
}

// dropRetry records and logs a batch whose retry failed. The count is kept so
// Drain reports the loss.
func (w *persistWriter) dropRetry(batch map[bucketKey]*bucket, err error) {
	w.mu.Lock()
	w.dropped += len(batch)
	w.mu.Unlock()
	w.logf("usage stats: dropped %d buckets after a failed retry: %v", len(batch), err)
}

// batchClaim is what next found under the writer mutex.
type batchClaim struct {
	// batch is the claimed deltas; valid only when claimed is true.
	batch map[bucketKey]*bucket
	// claimed is true when a batch was taken and its write is now in flight.
	claimed bool
	// stopped is true when Close has run, so no batch may be claimed.
	stopped bool
}

// next claims the pending deltas as one batch and marks its write in flight.
// The claim is taken under the writer mutex with stopped still false, and a
// claim is the only thing that starts a write, so a Close that has completed by
// the time the mutex is acquired prevents any later write instead of racing the
// run loop's stop check.
func (w *persistWriter) next() batchClaim {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return batchClaim{stopped: true}
	}
	if len(w.pending) == 0 {
		return batchClaim{}
	}
	batch := w.pending
	w.pending = make(map[bucketKey]*bucket)
	w.writing = true
	return batchClaim{batch: batch, claimed: true}
}

// finish clears the in-flight marker and closes progress so drainers re-check
// whether a retry is parked or nothing is left to write.
func (w *persistWriter) finish() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writing = false
	close(w.progress)
	w.progress = make(chan struct{})
}

// abandon drops the pending and retry deltas and logs both counts. It runs only
// with no write in flight. Drainers are released by the stop channel.
func (w *persistWriter) abandon() {
	w.mu.Lock()
	dropped := len(w.pending)
	retried := len(w.retry)
	w.pending = nil
	w.retry = nil
	w.mu.Unlock()
	if dropped > 0 {
		w.logf("usage stats: dropped %d pending buckets: persistence writer closed", dropped)
	}
	if retried > 0 {
		w.logf("usage stats: dropped %d retry buckets: persistence writer closed", retried)
	}
}
