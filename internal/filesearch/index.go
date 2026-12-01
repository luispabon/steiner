package filesearch

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	// initialIndexGen is the Gen of the first streamed snapshot; Gen 0 means no
	// snapshot has been published yet.
	initialIndexGen = 1
	// indexNotifyInterval throttles streaming update notifications so a fast scan
	// cannot flood the picker.
	indexNotifyInterval = 50 * time.Millisecond
)

// Snapshot is one view of an index. Items grows while Scanning is true during
// the first scan; because a Snapshot keeps the slice it was given, earlier
// snapshots stay valid as the index appends. A completed scan publishes a
// sorted, complete slice. Callers must not modify Items.
type Snapshot struct {
	Items     []Item
	Gen       uint64
	Scanning  bool
	Truncated bool
	Err       error
}

// Index maintains the sorted path snapshot a file picker searches.
//
// The first scan streams: snapshots return the growing prefix under one Gen so
// the searcher's prefix cache applies. A later Refresh scans a new snapshot off
// to the side and swaps it in only when complete (stale-while-revalidate),
// bumping Gen. A sorted, complete snapshot is always published under a new Gen,
// and tracked files deleted from the worktree are dropped then.
type Index struct {
	root       string
	scanFn     scanFunc
	maxEntries int

	mu         sync.Mutex
	visible    []Item
	building   []Item
	gen        uint64
	scanning   bool
	truncated  bool
	err        error
	closed     bool
	cancel     context.CancelFunc
	updates    chan struct{}
	lastNotify time.Time
	wg         sync.WaitGroup
}

type scanFunc func(ctx context.Context, root string, maxEntries int, emit func([]string)) (scanSummary, error)

// NewIndex returns an index for root. The root is resolved through symlinks so
// a symlinked root is indexed by its target.
func NewIndex(root string) *Index {
	return &Index{
		root:       resolveRoot(root),
		scanFn:     scan,
		maxEntries: maxIndexEntries,
		updates:    make(chan struct{}, 1),
	}
}

// Root returns the resolved root the index scans.
func (i *Index) Root() string { return i.root }

// Updates returns the channel notified when the snapshot changes. Notifications
// are coalesced and throttled while streaming; the channel is closed by Close.
func (i *Index) Updates() <-chan struct{} { return i.updates }

// Snapshot returns the current view without blocking a running scan.
func (i *Index) Snapshot() Snapshot {
	i.mu.Lock()
	defer i.mu.Unlock()
	return Snapshot{Items: i.visible, Gen: i.gen, Scanning: i.scanning, Truncated: i.truncated, Err: i.err}
}

// Refresh starts a scan. It is a no-op while another scan runs or after Close.
func (i *Index) Refresh() {
	i.mu.Lock()
	if i.closed || i.scanning {
		i.mu.Unlock()
		return
	}
	streaming := i.gen == 0
	if streaming {
		i.gen = initialIndexGen
	}
	ctx, cancel := context.WithCancel(context.Background())
	i.cancel = cancel
	i.scanning = true
	i.wg.Add(1)
	i.mu.Unlock()

	go func() {
		defer i.wg.Done()
		defer cancel()
		i.run(ctx, streaming)
	}()
}

// Close cancels a running scan, waits for it, and closes the update channel. It
// is safe to call more than once; later calls return immediately.
func (i *Index) Close() {
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return
	}
	i.closed = true
	cancel := i.cancel
	i.cancel = nil
	i.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	i.wg.Wait()
	close(i.updates)
}

func (i *Index) run(ctx context.Context, streaming bool) {
	emit := func(paths []string) {
		i.mu.Lock()
		defer i.mu.Unlock()
		if i.closed {
			return
		}
		for _, rel := range paths {
			item := NewItem(rel)
			if streaming {
				i.visible = append(i.visible, item)
			} else {
				i.building = append(i.building, item)
			}
		}
		// A refresh appends to a private snapshot that stays invisible until the
		// scan completes, so only the streaming first scan notifies per batch.
		if streaming {
			i.notifyLocked(false)
		}
	}
	summary, err := i.scanFn(ctx, i.root, i.maxEntries, emit)

	i.mu.Lock()
	source := i.visible
	if !streaming {
		source = i.building
	}
	i.mu.Unlock()

	var next []Item
	if err == nil {
		next = sortedItems(source, summary.deleted)
	}

	i.mu.Lock()
	defer i.mu.Unlock()
	i.scanning = false
	i.cancel = nil
	if i.closed {
		return
	}
	if err != nil {
		if ctx.Err() != nil {
			// Cancelled by Close: keep the previous snapshot untouched.
			return
		}
		i.err = err
		i.building = nil
		i.notifyLocked(true)
		return
	}
	i.err = nil
	i.truncated = summary.truncated
	i.visible = next
	i.building = nil
	i.gen++
	i.notifyLocked(true)
}

func (i *Index) notifyLocked(force bool) {
	if i.closed {
		return
	}
	now := time.Now()
	if !force && now.Sub(i.lastNotify) < indexNotifyInterval {
		return
	}
	i.lastNotify = now
	select {
	case i.updates <- struct{}{}:
	default:
	}
}

// sortedItems returns a sorted copy of source without deleted paths. It never
// reuses source's backing array because readers may still hold it.
func sortedItems(source []Item, deleted map[string]struct{}) []Item {
	out := make([]Item, 0, len(source))
	for _, item := range source {
		if _, ok := deleted[item.Path]; ok {
			continue
		}
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b Item) int { return strings.Compare(a.Path, b.Path) })
	return out
}
