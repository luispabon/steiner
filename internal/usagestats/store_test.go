package usagestats

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestStoreLoadFixture(t *testing.T) {
	fixturePath := filepath.Join("testdata", "cache-stats.json")
	data, err := os.ReadFile(fixturePath)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}

	var sf storeFile
	if err := json.Unmarshal(data, &sf); err != nil {
		t.Fatalf("parse fixture: %v", err)
	}

	if sf.SchemaVersion != 1 {
		t.Errorf("schema_version: got %d, want 1", sf.SchemaVersion)
	}
	if len(sf.Entries) != 2 {
		t.Errorf("entries count: got %d, want 2", len(sf.Entries))
	}

	// Verify first entry.
	e0 := sf.Entries[0]
	if e0.Provider != "anthropic" {
		t.Errorf("entry[0].provider: got %q, want %q", e0.Provider, "anthropic")
	}
	if e0.Requests != 5 {
		t.Errorf("entry[0].requests: got %d, want 5", e0.Requests)
	}
	if e0.CacheReadTokens != 450 {
		t.Errorf("entry[0].cache_read_tokens: got %d, want 450", e0.CacheReadTokens)
	}
}

func TestStoreLoadMissingFile(t *testing.T) {
	dir := t.TempDir()
	clock := newMockClock(time.Now())

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return filepath.Join(dir, "nonexistent.json") }

	s := newStore(clock.Now)
	buckets := s.load()

	if len(buckets) != 0 {
		t.Errorf("load missing file: got %d buckets, want 0", len(buckets))
	}
}

func TestStoreLoadCorruptJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "corrupt.json")
	if err := os.WriteFile(path, []byte("not json"), 0o644); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}

	clock := newMockClock(time.Now())

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)
	buckets := s.load()

	if len(buckets) != 0 {
		t.Errorf("load corrupt JSON: got %d buckets, want 0", len(buckets))
	}
}

func TestStoreLoadUnknownSchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "unknown.json")
	data, _ := json.Marshal(storeFile{SchemaVersion: 999, Entries: []storeEntry{}})
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write unknown schema: %v", err)
	}

	clock := newMockClock(time.Now())

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)
	buckets := s.load()

	if len(buckets) != 0 {
		t.Errorf("load unknown schema: got %d buckets, want 0", len(buckets))
	}
}

func TestStoreLoadWithPruning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "pruned.json")

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
	oldHour := now.Add(-40 * 24 * time.Hour).Truncate(time.Hour)
	newHour := now.Add(-2 * 24 * time.Hour).Truncate(time.Hour)

	entries := []storeEntry{
		{Provider: "p1", ProviderType: "t1", Model: "m1", HourUnix: oldHour.Unix(), Requests: 1},
		{Provider: "p2", ProviderType: "t2", Model: "m2", HourUnix: newHour.Unix(), Requests: 2},
	}
	sf := storeFile{SchemaVersion: 1, Entries: entries}
	data, _ := json.Marshal(sf)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)
	buckets := s.load()

	// Only the new entry (within 33 days) should be kept.
	if len(buckets) != 1 {
		t.Errorf("load with pruning: got %d buckets, want 1", len(buckets))
	}

	key := bucketKey{providerAlias: "p2", providerType: "t2", backendModelID: "m2", hourUnix: newHour.Unix(), source: SourceUnknown}
	if _, ok := buckets[key]; !ok {
		t.Errorf("expected bucket not found: %+v", key)
	}
}

func TestStoreWriteRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "roundtrip.json")

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)

	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	// Create initial store.
	s1 := newStore(clock.Now)

	// Record an observation.
	key := bucketKey{
		providerAlias:  "test",
		providerType:   "openai",
		backendModelID: "gpt-4",
		hourUnix:       hour.Unix(),
	}
	delta := &bucket{
		Requests:          1,
		InputTokens:       100,
		CacheReadTokens:   50,
		CacheCreateTokens: 25,
		CompletionTokens:  75,
	}

	if err := s1.writeBatch(map[bucketKey]*bucket{key: delta}); err != nil {
		t.Fatalf("write: %v", err)
	}

	// Load from a new store instance.
	s2 := newStore(clock.Now)
	loaded := s2.load()

	if len(loaded) != 1 {
		t.Errorf("load after write: got %d buckets, want 1", len(loaded))
	}

	if b, ok := loaded[key]; !ok {
		t.Errorf("bucket not found")
	} else {
		if b.Requests != 1 {
			t.Errorf("requests: got %d, want 1", b.Requests)
		}
		if b.CacheReadTokens != 50 {
			t.Errorf("cache_read_tokens: got %d, want 50", b.CacheReadTokens)
		}
	}
}

func TestStoreAdditiveMerge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "merge.json")

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)

	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	// Initial write.
	s := newStore(clock.Now)
	key := bucketKey{
		providerAlias:  "p1",
		providerType:   "t1",
		backendModelID: "m1",
		hourUnix:       hour.Unix(),
	}
	delta1 := &bucket{Requests: 1, InputTokens: 100}
	if err := s.writeBatch(map[bucketKey]*bucket{key: delta1}); err != nil {
		t.Fatalf("first write: %v", err)
	}

	// Second write: add more to the same hour.
	delta2 := &bucket{Requests: 2, InputTokens: 200}
	if err := s.writeBatch(map[bucketKey]*bucket{key: delta2}); err != nil {
		t.Fatalf("second write: %v", err)
	}

	// Load and verify additive merge.
	s2 := newStore(clock.Now)
	loaded := s2.load()

	b := loaded[key]
	if b.Requests != 3 { // 1 + 2
		t.Errorf("requests after merge: got %d, want 3", b.Requests)
	}
	if b.InputTokens != 300 { // 100 + 200
		t.Errorf("input tokens after merge: got %d, want 300", b.InputTokens)
	}
}

func TestStoreConcurrentRecords(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "concurrent.json")

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)

	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)

	// Run concurrent writes.
	key := bucketKey{
		providerAlias:  "p1",
		providerType:   "t1",
		backendModelID: "m1",
		hourUnix:       hour.Unix(),
	}

	n := 10
	var wg sync.WaitGroup
	errs := make([]error, n)
	wg.Add(n)

	for i := 0; i < n; i++ {
		go func(i int) {
			defer wg.Done()
			delta := &bucket{Requests: 1, InputTokens: 10}
			errs[i] = s.writeBatch(map[bucketKey]*bucket{key: delta})
		}(i)
	}

	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent write %d: %v", i, err)
		}
	}

	// Load and verify totals.
	// The file lock in writeBatch must serialize the read-modify-write cycle so
	// that all n concurrent deltas are reflected exactly, with none lost.
	s2 := newStore(clock.Now)
	loaded := s2.load()

	b := loaded[key]
	if b.Requests != n {
		t.Errorf("concurrent requests: got %d, want %d", b.Requests, n)
	}
	if b.InputTokens != n*10 {
		t.Errorf("concurrent input tokens: got %d, want %d", b.InputTokens, n*10)
	}
}

func TestStoreWriteCreatesDirs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "subdir1", "subdir2", "stats.json")

	now := time.Now()
	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)
	key := bucketKey{providerAlias: "p", providerType: "t", backendModelID: "m", hourUnix: now.Unix()}
	delta := &bucket{Requests: 1}

	if err := s.writeBatch(map[bucketKey]*bucket{key: delta}); err != nil {
		t.Fatalf("write: %v", err)
	}

	if _, err := os.Stat(path); err != nil {
		t.Errorf("file not created: %v", err)
	}
}

func TestStoreWritePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "perms.json")

	now := time.Now()
	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)
	key := bucketKey{providerAlias: "p", providerType: "t", backendModelID: "m", hourUnix: now.Unix()}
	delta := &bucket{Requests: 1}

	if err := s.writeBatch(map[bucketKey]*bucket{key: delta}); err != nil {
		t.Fatalf("write: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}

	// Windows synthesizes mode bits, so only Unix reports the 0o600 production sets.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("file perms: got %o, want 0o600", info.Mode().Perm())
	}
}

func TestStorePruningOnWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "prune-write.json")

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)

	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	// Write an old entry on disk first.
	s := newStore(clock.Now)
	oldHour := now.Add(-40 * 24 * time.Hour).Truncate(time.Hour)
	oldKey := bucketKey{
		providerAlias:  "old",
		providerType:   "t",
		backendModelID: "m",
		hourUnix:       oldHour.Unix(),
	}
	oldDelta := &bucket{Requests: 1}
	if err := s.writeBatch(map[bucketKey]*bucket{oldKey: oldDelta}); err != nil {
		t.Fatalf("write old: %v", err)
	}

	// Now write a new entry.
	newHour := now.Truncate(time.Hour)
	newKey := bucketKey{
		providerAlias:  "new",
		providerType:   "t",
		backendModelID: "m",
		hourUnix:       newHour.Unix(),
	}
	newDelta := &bucket{Requests: 1}
	if err := s.writeBatch(map[bucketKey]*bucket{newKey: newDelta}); err != nil {
		t.Fatalf("write new: %v", err)
	}

	// Load and verify only new entry remains.
	s2 := newStore(clock.Now)
	loaded := s2.load()

	if len(loaded) != 1 {
		t.Errorf("after prune write: got %d buckets, want 1", len(loaded))
	}

	if _, ok := loaded[newKey]; !ok {
		t.Errorf("new entry not found")
	}
	if _, ok := loaded[oldKey]; ok {
		t.Errorf("old entry not pruned")
	}
}

func TestStorePruningBoundary(t *testing.T) {
	tests := []struct {
		name       string
		ageHours   int
		shouldKeep bool
	}{
		{"just inside 33 days", 33*24 - 1, true},
		{"exactly 33 days", 33 * 24, true},
		{"just outside 33 days", 33*24 + 1, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "boundary-"+tt.name+".json")

			now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
			hour := now.Add(-time.Duration(tt.ageHours) * time.Hour).Truncate(time.Hour)

			clock := newMockClock(now)

			oldPath := storePath
			defer func() { storePath = oldPath }()
			storePath = func() string { return path }

			s := newStore(clock.Now)
			key := bucketKey{
				providerAlias:  "p",
				providerType:   "t",
				backendModelID: "m",
				hourUnix:       hour.Unix(),
			}
			delta := &bucket{Requests: 1}

			if err := s.writeBatch(map[bucketKey]*bucket{key: delta}); err != nil {
				t.Fatalf("write: %v", err)
			}

			s2 := newStore(clock.Now)
			loaded := s2.load()

			found := len(loaded) > 0
			if found != tt.shouldKeep {
				t.Errorf("should keep: got %v, want %v", found, tt.shouldKeep)
			}
		})
	}
}

func TestStoreWriteRefusesUnreadableFile(t *testing.T) {
	tests := []struct {
		name    string
		data    []byte
		wantErr error
	}{
		{"malformed json", []byte("not json"), errStoreCorrupt},
		{"whitespace only", []byte(" \n\t"), errStoreCorrupt},
		{"null document", []byte("null"), errStoreUnsupportedSchema},
		{"invalid entry", []byte(`{"schema_version":2,"entries":[{"requests":"many"}]}`), errStoreCorrupt},
		{"trailing data", []byte(`{"schema_version":2,"entries":[]}{"schema_version":2}`), errStoreCorrupt},
		{"unsupported schema version", []byte("{\"schema_version\":999,\"entries\":[]}"), errStoreUnsupportedSchema},
		{"next schema version", []byte("{\"schema_version\":4,\"entries\":[]}"), errStoreUnsupportedSchema},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "cache-stats.json")
			if err := os.WriteFile(path, tt.data, 0o600); err != nil {
				t.Fatalf("write existing file: %v", err)
			}

			now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
			clock := newMockClock(now)

			oldPath := storePath
			defer func() { storePath = oldPath }()
			storePath = func() string { return path }

			s := newStore(clock.Now)
			key := bucketKey{
				providerAlias:  "p1",
				providerType:   "t1",
				backendModelID: "m1",
				hourUnix:       now.Truncate(time.Hour).Unix(),
			}

			err := s.writeBatch(map[bucketKey]*bucket{key: {Requests: 1}})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("write over unreadable file: got error %v, want %v", err, tt.wantErr)
			}

			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read file after refused write: %v", err)
			}
			if !bytes.Equal(got, tt.data) {
				t.Errorf("file changed after refused write: got %q, want %q", got, tt.data)
			}

			if loaded := s.load(); len(loaded) != 0 {
				t.Errorf("load after refused write: got %d buckets, want 0", len(loaded))
			}
		})
	}
}

func TestStoreWriteOverEmptyFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write empty file: %v", err)
	}

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)
	key := bucketKey{providerAlias: "p1", providerType: "t1", backendModelID: "m1", hourUnix: now.Truncate(time.Hour).Unix()}
	if err := s.writeBatch(map[bucketKey]*bucket{key: {Requests: 1}}); err != nil {
		t.Fatalf("write over empty file: %v", err)
	}

	loaded := s.load()
	if _, ok := loaded[key]; !ok {
		t.Errorf("expected written bucket after empty file write, got %+v", loaded)
	}
}

func TestStoreWritePreservesLegacySchema(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy-write.json")

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)

	legacyEntries := []storeEntry{
		{Provider: "p1", ProviderType: "t1", Model: "m1", HourUnix: hour.Unix(), Requests: 3, InputTokens: 30},
	}
	legacyData, err := json.Marshal(storeFile{SchemaVersion: legacySchemaVersion, Entries: legacyEntries})
	if err != nil {
		t.Fatalf("marshal legacy file: %v", err)
	}
	if err := os.WriteFile(path, legacyData, 0o600); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}

	clock := newMockClock(now)

	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)
	newKey := bucketKey{providerAlias: "p2", providerType: "t2", backendModelID: "m2", hourUnix: hour.Unix()}
	if err := s.writeBatch(map[bucketKey]*bucket{newKey: {Requests: 1}}); err != nil {
		t.Fatalf("write over legacy file: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read upgraded file: %v", err)
	}
	var sf storeFile
	if err := json.Unmarshal(data, &sf); err != nil {
		t.Fatalf("parse upgraded file: %v", err)
	}
	if sf.SchemaVersion != schemaVersion {
		t.Errorf("schema_version after legacy write: got %d, want %d", sf.SchemaVersion, schemaVersion)
	}
	if len(sf.Entries) != 2 {
		t.Errorf("entries after legacy write: got %+v, want the legacy entry plus the new one", sf.Entries)
	}

	loaded := s.load()
	legacyKey := bucketKey{providerAlias: "p1", providerType: "t1", backendModelID: "m1", hourUnix: hour.Unix(), source: SourceUnknown}
	b, ok := loaded[legacyKey]
	if !ok {
		t.Fatalf("legacy entry lost on write, loaded = %+v", loaded)
	}
	if b.Requests != 3 || b.InputTokens != 30 {
		t.Errorf("legacy bucket after write: got %+v, want Requests=3 InputTokens=30", b)
	}
	if _, ok := loaded[newKey]; !ok {
		t.Errorf("new bucket missing after legacy write, loaded = %+v", loaded)
	}
}

func TestStoreLoadLegacySchemaWithoutSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.json")

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)

	entries := []storeEntry{
		{Provider: "p1", ProviderType: "t1", Model: "m1", HourUnix: hour.Unix(), Requests: 3, InputTokens: 30},
	}
	data, _ := json.Marshal(storeFile{SchemaVersion: legacySchemaVersion, Entries: entries})
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write legacy file: %v", err)
	}

	clock := newMockClock(now)
	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s := newStore(clock.Now)
	buckets := s.load()

	// A legacySchemaVersion file predates storeEntry.Source and carries no
	// per-source attribution; it must decode as SourceUnknown, not
	// SourceParent, or pre-upgrade aggregate history would misrepresent
	// itself as current parent-run traffic in a per-source breakdown.
	key := bucketKey{providerAlias: "p1", providerType: "t1", backendModelID: "m1", hourUnix: hour.Unix(), source: SourceUnknown}
	b, ok := buckets[key]
	if !ok {
		t.Fatalf("expected legacy entry to decode as SourceUnknown, buckets = %+v", buckets)
	}
	if b.Requests != 3 || b.InputTokens != 30 {
		t.Errorf("legacy bucket: got %+v, want Requests=3 InputTokens=30", b)
	}
}

func TestStoreWriteRoundTripPreservesSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source-roundtrip.json")

	now := time.Date(2024, 6, 21, 12, 0, 0, 0, time.UTC)
	hour := now.Truncate(time.Hour)

	clock := newMockClock(now)
	oldPath := storePath
	defer func() { storePath = oldPath }()
	storePath = func() string { return path }

	s1 := newStore(clock.Now)
	key := bucketKey{providerAlias: "test", providerType: "openai", backendModelID: "gpt-4", hourUnix: hour.Unix(), source: SourceSubAgent}
	if err := s1.writeBatch(map[bucketKey]*bucket{key: {Requests: 1, InputTokens: 10}}); err != nil {
		t.Fatalf("write: %v", err)
	}

	s2 := newStore(clock.Now)
	loaded := s2.load()

	b, ok := loaded[key]
	if !ok {
		t.Fatalf("expected sub-agent bucket to round-trip, loaded = %+v", loaded)
	}
	if b.Requests != 1 || b.InputTokens != 10 {
		t.Errorf("round-tripped bucket: got %+v, want Requests=1 InputTokens=10", b)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read stored file: %v", err)
	}
	var sf storeFile
	if err := json.Unmarshal(data, &sf); err != nil {
		t.Fatalf("parse stored file: %v", err)
	}
	if sf.SchemaVersion != schemaVersion {
		t.Errorf("schema_version: got %d, want %d", sf.SchemaVersion, schemaVersion)
	}
	if len(sf.Entries) != 1 || sf.Entries[0].Source != "sub_agent" {
		t.Errorf("entries: got %+v, want one entry with source=sub_agent", sf.Entries)
	}
}

func TestBucketEntryMappingRoundTrip(t *testing.T) {
	key := bucketKey{
		providerAlias:  "prov-alias",
		providerType:   "anthropic",
		backendModelID: "model-1",
		hourUnix:       1718967600,
		source:         SourceAdvisor,
	}
	b := &bucket{
		Requests:                 1,
		InputTokens:              2,
		CacheReadTokens:          3,
		CacheCreateTokens:        4,
		CompletionTokens:         5,
		ReasoningTokens:          6,
		CacheReportedRequests:    7,
		CacheReportedInputTokens: 8,
		CostMicroUSD:             9,
		ReportedCostRequests:     10,
		UnpricedRequests:         11,
	}

	gotKey, gotBucket := bucketFromEntry(entryFromBucket(key, b), false)
	if gotKey != key {
		t.Errorf("key round-trip: got %+v, want %+v", gotKey, key)
	}
	if *gotBucket != *b {
		t.Errorf("bucket round-trip: got %+v, want %+v", *gotBucket, *b)
	}

	legacyKey, _ := bucketFromEntry(storeEntry{Provider: "p", Source: "parent"}, true)
	if legacyKey.source != SourceUnknown {
		t.Errorf("legacy key source: got %v, want %v", legacyKey.source, SourceUnknown)
	}
}

// mockClock provides a controllable time source for tests.
type mockClock struct {
	value atomic.Value
}

func newMockClock(t time.Time) *mockClock {
	mc := &mockClock{}
	mc.value.Store(t)
	return mc
}

func (mc *mockClock) Now() time.Time {
	return mc.value.Load().(time.Time)
}
