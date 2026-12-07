package usagestats

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/fsatomic"
)

// RetentionDays is how many days of hourly buckets the store keeps.
const RetentionDays = retentionDays

const (
	// retentionDays is 33 so the token dashboard can cover the same day of the
	// previous month through now (at most 31 days) plus the hourly bucket at
	// either boundary. The JSONL telemetry file (see telemetry.go) remains the
	// long-term benchmark substrate; this store stays the glanceable surface.
	retentionDays = 33
	// sourceSchemaVersion 2 adds storeEntry.Source so the persisted store can
	// break results down by call surface (parent/sub-agent/advisor).
	sourceSchemaVersion = 2
	// schemaVersion 3 adds reasoning tokens, cache-report presence and
	// provider-reported cost. decode backfills those fields for older files
	// (see backfillLegacyPresence).
	schemaVersion = 3
	// legacySchemaVersion is the oldest layout decode still accepts. It predates
	// storeEntry.Source, so those entries decode with an empty/unknown source
	// rather than being discarded.
	legacySchemaVersion = 1
)

var (
	storePath = defaultStorePath

	// errStoreCorrupt marks on-disk data that is not decodable JSON. Reads treat
	// it as an empty store; writes refuse to replace it.
	errStoreCorrupt = errors.New("store file is corrupt")
	// errStoreUnsupportedSchema marks a file written by a schema version this
	// build cannot migrate in place. Reads treat it as an empty store; writes
	// refuse to replace it.
	errStoreUnsupportedSchema = errors.New("store file has an unsupported schema version")
)

func defaultStorePath() string {
	if xdg := os.Getenv("XDG_STATE_HOME"); xdg != "" {
		return filepath.Join(xdg, "steiner", "cache-stats.json")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = os.TempDir()
	}
	return filepath.Join(home, ".local", "state", "steiner", "cache-stats.json")
}

// storeEntry is the on-disk representation of a bucket. Source is absent from
// files written before schema version 2; decodeBuckets treats a missing value
// as an unknown/unspecified source rather than failing to decode. The
// reasoning, cache-presence and cost fields are absent from files written
// before schema version 3; decode backfills them.
type storeEntry struct {
	Provider          string `json:"provider"`
	ProviderType      string `json:"provider_type"`
	Model             string `json:"model"`
	HourUnix          int64  `json:"hour_unix"`
	Source            string `json:"source,omitempty"`
	Requests          int    `json:"requests"`
	InputTokens       int    `json:"input_tokens"`
	CacheReadTokens   int    `json:"cache_read_tokens"`
	CacheCreateTokens int    `json:"cache_create_tokens"`
	CompletionTokens  int    `json:"completion_tokens"`

	ReasoningTokens          int   `json:"reasoning_tokens,omitempty"`
	CacheReportedRequests    int   `json:"cache_reported_requests,omitempty"`
	CacheReportedInputTokens int   `json:"cache_reported_input_tokens,omitempty"`
	CostMicroUSD             int64 `json:"cost_micro_usd,omitempty"`
	ReportedCostRequests     int   `json:"reported_cost_requests,omitempty"`
	UnpricedRequests         int   `json:"unpriced_requests,omitempty"`
}

// storeFile is the on-disk format.
type storeFile struct {
	SchemaVersion int          `json:"schema_version"`
	Entries       []storeEntry `json:"entries"`
}

// fileLocker abstracts platform-specific file locking. fd is the store's open
// handle on dataPath+".lock"; dataPath is the store file being protected, which
// only the windows locker needs to take its own byte-range lock on that sibling.
type fileLocker interface {
	lock(fd uintptr, dataPath string) error
	unlock(fd uintptr, dataPath string) error
}

// store manages durable persistence of cache stats.
type store struct {
	path   string
	locker fileLocker
	clock  func() time.Time

	// tightenOnce limits the best-effort chmod of pre-existing files to once
	// per process instead of every write.
	tightenOnce sync.Once
}

// newStore creates a new store. If clock is nil, time.Now is used.
func newStore(clock func() time.Time) *store {
	if clock == nil {
		clock = time.Now
	}
	return &store{
		path:   storePath(),
		locker: newFileLocker(),
		clock:  clock,
	}
}

// lockPath returns the path of the stable sibling file used for write locking.
func (s *store) lockPath() string {
	return s.path + ".lock"
}

// load reads the on-disk store and populates the buckets map.
// Missing file, corrupt JSON, or unknown schema → empty map, no error.
func (s *store) load() map[bucketKey]*bucket {
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return make(map[bucketKey]*bucket)
		}
		slog.Warn("usage stats store read failed; starting empty", "path", s.path, "error", err)
		return make(map[bucketKey]*bucket)
	}

	return s.decodeBuckets(data)
}

// decodeBuckets decodes entries from JSON data, applies pruning, and returns a bucket map.
// Unreadable data decodes as an empty map: the read path tolerates a damaged file.
func (s *store) decodeBuckets(data []byte) map[bucketKey]*bucket {
	buckets, err := s.decode(data)
	if err != nil {
		return make(map[bucketKey]*bucket)
	}
	return buckets
}

// decode decodes entries from JSON data, applies pruning, and returns a bucket map.
// Empty data decodes as an empty store. Corrupt data or an unsupported schema
// version returns an error so the write path can fail closed instead of
// replacing history it cannot read.
func (s *store) decode(data []byte) (map[bucketKey]*bucket, error) {
	buckets := make(map[bucketKey]*bucket)
	if len(data) == 0 {
		return buckets, nil
	}

	var sf storeFile
	if err := json.Unmarshal(data, &sf); err != nil {
		return nil, fmt.Errorf("%w: %w", errStoreCorrupt, err)
	}
	if sf.SchemaVersion < legacySchemaVersion || sf.SchemaVersion > schemaVersion {
		return nil, fmt.Errorf("%w: %d", errStoreUnsupportedSchema, sf.SchemaVersion)
	}

	// Entries from a pre-sourceSchemaVersion file predate storeEntry.Source: they
	// carry no per-source attribution at all, so decode them as SourceUnknown
	// rather than parseSourceName's default of SourceParent, which would
	// misrepresent pre-upgrade aggregate history as current parent-run
	// traffic in a per-source breakdown.
	legacySource := sf.SchemaVersion < sourceSchemaVersion
	// Entries from a pre-schemaVersion file predate the reasoning, cache-presence
	// and cost fields. Backfill them here, once, so aggregation only ever sees
	// schema 3 semantics and a later write persists the backfilled values.
	legacyPresence := sf.SchemaVersion < schemaVersion

	cutoff := s.clock().Add(-time.Duration(retentionDays) * 24 * time.Hour).Unix()
	for _, ent := range sf.Entries {
		if ent.HourUnix < cutoff {
			continue
		}
		source := SourceUnknown
		if !legacySource {
			source = parseSourceName(ent.Source)
		}
		key := bucketKey{
			providerAlias:  ent.Provider,
			providerType:   ent.ProviderType,
			backendModelID: ent.Model,
			hourUnix:       ent.HourUnix,
			source:         source,
		}
		b := &bucket{
			Requests:                 ent.Requests,
			InputTokens:              ent.InputTokens,
			CacheReadTokens:          ent.CacheReadTokens,
			CacheCreateTokens:        ent.CacheCreateTokens,
			CompletionTokens:         ent.CompletionTokens,
			ReasoningTokens:          ent.ReasoningTokens,
			CacheReportedRequests:    ent.CacheReportedRequests,
			CacheReportedInputTokens: ent.CacheReportedInputTokens,
			CostMicroUSD:             ent.CostMicroUSD,
			ReportedCostRequests:     ent.ReportedCostRequests,
			UnpricedRequests:         ent.UnpricedRequests,
		}
		if legacyPresence {
			backfillLegacyPresence(b)
		}
		buckets[key] = b
	}

	return buckets, nil
}

// backfillLegacyPresence rebuilds the presence fields for an entry decoded from
// a schema version that never recorded them. No request in those files carried
// a provider-reported cost, so every one of them is unpriced. Cache traffic is
// only claimed when the stored token sums prove the provider reported some: a
// zero cache read and zero cache create is indistinguishable from a provider
// that said nothing about caching, so such entries stay out of the hit rate's
// denominator instead of counting as misses.
func backfillLegacyPresence(b *bucket) {
	b.UnpricedRequests = b.Requests
	if b.CacheReadTokens+b.CacheCreateTokens > 0 {
		b.CacheReportedRequests = b.Requests
		b.CacheReportedInputTokens = b.InputTokens + b.CacheReadTokens + b.CacheCreateTokens
	}
}

// atomicWrite marshals buckets to JSON and writes to disk with temp+rename.
func (s *store) atomicWrite(buckets map[bucketKey]*bucket) error {
	entries := make([]storeEntry, 0, len(buckets))
	for key, b := range buckets {
		entries = append(entries, storeEntry{
			Provider:                 key.providerAlias,
			ProviderType:             key.providerType,
			Model:                    key.backendModelID,
			HourUnix:                 key.hourUnix,
			Source:                   sourceName(key.source),
			Requests:                 b.Requests,
			InputTokens:              b.InputTokens,
			CacheReadTokens:          b.CacheReadTokens,
			CacheCreateTokens:        b.CacheCreateTokens,
			CompletionTokens:         b.CompletionTokens,
			ReasoningTokens:          b.ReasoningTokens,
			CacheReportedRequests:    b.CacheReportedRequests,
			CacheReportedInputTokens: b.CacheReportedInputTokens,
			CostMicroUSD:             b.CostMicroUSD,
			ReportedCostRequests:     b.ReportedCostRequests,
			UnpricedRequests:         b.UnpricedRequests,
		})
	}

	data, err := json.Marshal(storeFile{
		SchemaVersion: schemaVersion,
		Entries:       entries,
	})
	if err != nil {
		return fmt.Errorf("marshal store: %w", err)
	}

	if err := fsatomic.WriteFile(s.path, data, 0o600); err != nil {
		return fmt.Errorf("write store file: %w", err)
	}

	return nil
}

// writeBatch persists every delta in a single locked read, merge and atomic
// write, so a batch of coalesced observations costs one cross-process lock
// acquisition. The merge stays additive: each key's counts and token sums are
// added to the entry already on disk.
func (s *store) writeBatch(deltas map[bucketKey]*bucket) error {
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create store dir: %w", err)
	}

	s.tightenOnce.Do(func() {
		// Best-effort tighten of files created by older versions.
		if err := os.Chmod(s.path, 0o600); err != nil && !os.IsNotExist(err) {
			slog.Warn("tighten cache-stats file mode", "path", s.path, "error", err)
		}
		if err := os.Chmod(s.lockPath(), 0o600); err != nil && !os.IsNotExist(err) {
			slog.Warn("tighten cache-stats lock file mode", "path", s.lockPath(), "error", err)
		}
	})

	// The lock is taken on a dedicated sibling file, never on the data file
	// itself: flock binds to the open file description (the inode at open
	// time), and atomicWrite replaces the data file's inode via rename on
	// every write. Locking the data file would let a writer that opened it
	// before someone else's rename hold a lock on an unlinked inode, read
	// stale data, and clobber the newer state on its own rename.
	f, err := os.OpenFile(s.lockPath(), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open store lock file: %w", err)
	}
	defer f.Close() //nolint:errcheck

	if err := s.locker.lock(f.Fd(), s.path); err != nil {
		return fmt.Errorf("lock store file: %w", err)
	}
	defer func() {
		_ = s.locker.unlock(f.Fd(), s.path)
	}()

	currentData, err := os.ReadFile(s.path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read current store: %w", err)
	}

	diskBuckets, err := s.decode(currentData)
	if err != nil {
		// Fail closed: leave the existing file byte-for-byte untouched rather
		// than overwrite history this build cannot read.
		return fmt.Errorf("decode current store: %w", err)
	}

	for key, delta := range deltas {
		b, ok := diskBuckets[key]
		if !ok {
			b = &bucket{}
			diskBuckets[key] = b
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

	cutoff := s.clock().Add(-time.Duration(retentionDays) * 24 * time.Hour).Unix()
	for key := range diskBuckets {
		if key.hourUnix < cutoff {
			delete(diskBuckets, key)
		}
	}

	return s.atomicWrite(diskBuckets)
}
