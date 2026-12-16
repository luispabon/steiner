package acp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/session"
)

func newListingStore(t *testing.T, entries []session.IndexEntry) *session.Store {
	t.Helper()
	dir := t.TempDir()
	data, err := json.Marshal(entries)
	if err != nil {
		t.Fatalf("marshal index: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.json"), data, 0o600); err != nil {
		t.Fatalf("write index: %v", err)
	}
	store, err := session.NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	return store
}

func saveListingEntry(t *testing.T, store *session.Store, entry session.IndexEntry) {
	t.Helper()
	sess := session.Session{
		ID:          entry.ID,
		CreatedAt:   entry.CreatedAt,
		UpdatedAt:   entry.UpdatedAt,
		Title:       entry.Title,
		Model:       entry.Model,
		Group:       entry.Group,
		ThreadID:    entry.ThreadID,
		ProjectRoot: entry.ProjectRoot,
	}
	if sess.CreatedAt.IsZero() {
		sess.CreatedAt = entry.UpdatedAt
	}
	if err := store.Save(sess); err != nil {
		t.Fatalf("Save(%s) failed: %v", entry.ID, err)
	}
}

func sessionIDs(resp sdk.ListSessionsResponse) []string {
	ids := make([]string, 0, len(resp.Sessions))
	for _, info := range resp.Sessions {
		ids = append(ids, string(info.SessionId))
	}
	return ids
}

func assertSessionIDs(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("session IDs = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("session ID[%d] = %q, want %q (all = %v)", i, got[i], want[i], got)
		}
	}
}

func TestListStoredSessionsFiltersAndMapsEntries(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	base := time.Date(2026, 2, 3, 4, 5, 6, 123000000, time.UTC)
	// TUI-style entries saved through the store carry title, thread and root.
	saveListingEntry(t, store, session.IndexEntry{
		ID: "a-older", ThreadID: "a-older", ProjectRoot: "/work/a", Title: "Older", UpdatedAt: base.Add(-time.Hour),
	})
	saveListingEntry(t, store, session.IndexEntry{
		ID: "a-newer", ThreadID: "a-newer", ProjectRoot: "/work/a", Title: "Newer", UpdatedAt: base,
	})
	saveListingEntry(t, store, session.IndexEntry{
		ID: "other-root", ThreadID: "other-root", ProjectRoot: "/work/b", Title: "Other", UpdatedAt: base,
	})
	saveListingEntry(t, store, session.IndexEntry{
		ID: "no-root", ThreadID: "no-root", Title: "Legacy", UpdatedAt: base,
	})

	resp, err := listStoredSessions(store, "/work/a", "")
	if err != nil {
		t.Fatalf("listStoredSessions() error = %v", err)
	}
	assertSessionIDs(t, sessionIDs(resp), []string{"a-newer", "a-older"})
	if resp.NextCursor != nil {
		t.Errorf("NextCursor = %q, want nil for unfiltered listing", *resp.NextCursor)
	}
	for _, info := range resp.Sessions {
		if info.Cwd != "/work/a" {
			t.Errorf("SessionInfo.Cwd = %q, want canonical cwd %q", info.Cwd, "/work/a")
		}
		if info.Title == nil {
			t.Fatalf("SessionInfo.Title = nil for %s", info.SessionId)
		}
		if info.UpdatedAt == nil {
			t.Fatalf("SessionInfo.UpdatedAt = nil for %s", info.SessionId)
		}
		ts, err := time.Parse(time.RFC3339Nano, *info.UpdatedAt)
		if err != nil {
			t.Fatalf("UpdatedAt %q is not RFC3339: %v", *info.UpdatedAt, err)
		}
		if ts.IsZero() {
			t.Errorf("UpdatedAt = zero for %s", info.SessionId)
		}
	}
	if *resp.Sessions[0].Title != "Newer" || *resp.Sessions[1].Title != "Older" {
		t.Errorf("titles = (%q, %q), want (Newer, Older)", *resp.Sessions[0].Title, *resp.Sessions[1].Title)
	}
	if resp.Sessions[0].UpdatedAt == nil || *resp.Sessions[0].UpdatedAt != base.Format(time.RFC3339Nano) {
		t.Errorf("newest UpdatedAt = %v, want %q", resp.Sessions[0].UpdatedAt, base.Format(time.RFC3339Nano))
	}

	nonCanonical, err := listStoredSessions(store, "/work/a/", "")
	if err != nil {
		t.Fatalf("listStoredSessions(non-canonical) error = %v", err)
	}
	if len(nonCanonical.Sessions) != 0 {
		t.Errorf("non-canonical cwd matched %v, want none", sessionIDs(nonCanonical))
	}
}

func TestListStoredSessionsGroupsNewestRecordPerThread(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	saveListingEntry(t, store, session.IndexEntry{
		ID: "thread-old", ThreadID: "thread-a", ProjectRoot: "/work/a", Title: "Old title", UpdatedAt: base.Add(time.Hour),
	})
	saveListingEntry(t, store, session.IndexEntry{
		ID: "thread-new", ThreadID: "thread-a", ProjectRoot: "/work/a", Title: "New title", UpdatedAt: base.Add(3 * time.Hour),
	})
	// A legacy record without ThreadID is its own thread, and a later record
	// naming that ID as its thread joins it.
	saveListingEntry(t, store, session.IndexEntry{
		ID: "legacy-thread", ThreadID: "", ProjectRoot: "/work/a", Title: "Legacy old", UpdatedAt: base.Add(2 * time.Hour),
	})
	saveListingEntry(t, store, session.IndexEntry{
		ID: "legacy-child", ThreadID: "legacy-thread", ProjectRoot: "/work/a", Title: "Legacy latest", UpdatedAt: base.Add(4 * time.Hour),
	})
	saveListingEntry(t, store, session.IndexEntry{
		ID: "solo", ThreadID: "", ProjectRoot: "/work/a", Title: "Solo", UpdatedAt: base,
	})

	resp, err := listStoredSessions(store, "/work/a", "")
	if err != nil {
		t.Fatalf("listStoredSessions() error = %v", err)
	}
	// Each thread is listed once under its thread ID, not its record ID.
	assertSessionIDs(t, sessionIDs(resp), []string{"legacy-thread", "thread-a", "solo"})
	if *resp.Sessions[0].Title != "Legacy latest" || *resp.Sessions[1].Title != "New title" {
		t.Errorf("titles = (%q, %q), want latest thread winners", *resp.Sessions[0].Title, *resp.Sessions[1].Title)
	}
	if want := base.Add(3 * time.Hour).Format(time.RFC3339Nano); *resp.Sessions[1].UpdatedAt != want {
		t.Errorf("thread-a UpdatedAt = %q, want newest record %q", *resp.Sessions[1].UpdatedAt, want)
	}
}

func TestListStoredSessionsTieBreaksByThreadID(t *testing.T) {
	base := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	// Deliberately reverse-sorted input proves ordering does not rely on index order.
	store := newListingStore(t, []session.IndexEntry{
		{ID: "zzz", ThreadID: "thread-z", ProjectRoot: "/work/a", Title: "Z", UpdatedAt: base},
		{ID: "tie-b", ThreadID: "shared", ProjectRoot: "/work/a", Title: "Tie B", UpdatedAt: base},
		{ID: "mmm", ThreadID: "thread-m", ProjectRoot: "/work/a", Title: "M", UpdatedAt: base},
		{ID: "tie-a", ThreadID: "shared", ProjectRoot: "/work/a", Title: "Tie A", UpdatedAt: base},
		{ID: "aaa", ThreadID: "thread-a", ProjectRoot: "/work/a", Title: "A", UpdatedAt: base},
	})

	resp, err := listStoredSessions(store, "/work/a", "")
	if err != nil {
		t.Fatalf("listStoredSessions() error = %v", err)
	}
	// Equal UpdatedAt sorts by thread ID; the shared thread keeps its smallest-ID record.
	assertSessionIDs(t, sessionIDs(resp), []string{"shared", "thread-a", "thread-m", "thread-z"})
	if *resp.Sessions[0].Title != "Tie A" {
		t.Errorf("shared thread winner title = %q, want %q", *resp.Sessions[0].Title, "Tie A")
	}
}

func TestListStoredSessionsPagination(t *testing.T) {
	const total = 120
	base := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	entries := make([]session.IndexEntry, 0, total+1)
	for i := total - 1; i >= 0; i-- {
		id := fmt.Sprintf("session-%03d", i)
		entries = append(entries, session.IndexEntry{
			ID:          id,
			ThreadID:    id,
			ProjectRoot: "/work/a",
			Title:       fmt.Sprintf("Title %d", i),
			UpdatedAt:   base.Add(time.Duration(i) * time.Minute),
		})
	}
	// An older record in an existing thread must not expand the grouped list.
	entries = append(entries, session.IndexEntry{
		ID: "session-050-old", ThreadID: "session-050", ProjectRoot: "/work/a", Title: "Old", UpdatedAt: base.Add(50 * time.Minute).Add(-time.Second),
	})
	store := newListingStore(t, entries)

	full, err := listStoredSessions(store, "/work/a", "")
	if err != nil {
		t.Fatalf("listStoredSessions() error = %v", err)
	}
	if len(full.Sessions) != total {
		t.Fatalf("unpaged session count = %d, want %d", len(full.Sessions), total)
	}
	if full.NextCursor != nil {
		t.Errorf("unpaged NextCursor = %q, want nil", *full.NextCursor)
	}
	if got := string(full.Sessions[0].SessionId); got != "session-119" {
		t.Errorf("first unpaged session = %q, want session-119", got)
	}
	if got := string(full.Sessions[total-1].SessionId); got != "session-000" {
		t.Errorf("last unpaged session = %q, want session-000", got)
	}

	zero := encodeSessionListCursor(0)
	first, err := listStoredSessions(store, "/work/a", zero)
	if err != nil {
		t.Fatalf("listStoredSessions(page zero) error = %v", err)
	}
	if len(first.Sessions) != sessionListPageSize {
		t.Fatalf("page zero count = %d, want %d", len(first.Sessions), sessionListPageSize)
	}
	if first.NextCursor == nil {
		t.Fatal("page zero NextCursor = nil, want continuation")
	}
	if want := encodeSessionListCursor(sessionListPageSize); *first.NextCursor != want {
		t.Errorf("page zero NextCursor = %q, want stable %q", *first.NextCursor, want)
	}

	cursor := zero
	var gotIDs []string
	var pageSizes []int
	for {
		resp, err := listStoredSessions(store, "/work/a", cursor)
		if err != nil {
			t.Fatalf("listStoredSessions(cursor %q) error = %v", cursor, err)
		}
		pageSizes = append(pageSizes, len(resp.Sessions))
		gotIDs = append(gotIDs, sessionIDs(resp)...)
		if resp.NextCursor == nil {
			break
		}
		cursor = *resp.NextCursor
	}
	assertSessionIDs(t, gotIDs, sessionIDs(full))
	wantSizes := []int{50, 50, 20}
	if len(pageSizes) != len(wantSizes) {
		t.Fatalf("page sizes = %v, want %v", pageSizes, wantSizes)
	}
	for i := range wantSizes {
		if pageSizes[i] != wantSizes[i] {
			t.Errorf("page %d size = %d, want %d", i, pageSizes[i], wantSizes[i])
		}
	}
}

func TestListStoredSessionsCursorValidation(t *testing.T) {
	base := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	store := newListingStore(t, []session.IndexEntry{
		{ID: "one", ThreadID: "one", ProjectRoot: "/work/a", Title: "One", UpdatedAt: base},
		{ID: "two", ThreadID: "two", ProjectRoot: "/work/a", Title: "Two", UpdatedAt: base.Add(-time.Minute)},
	})

	encodeRaw := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	tests := []struct {
		name   string
		cursor string
	}{
		{name: "not base64", cursor: "!!!"},
		{name: "wrong version", cursor: encodeRaw("v2:0")},
		{name: "missing version", cursor: encodeRaw("5")},
		{name: "empty offset", cursor: encodeRaw("v1:")},
		{name: "non-numeric offset", cursor: encodeRaw("v1:abc")},
		{name: "negative offset", cursor: encodeRaw("v1:-1")},
		{name: "padded base64", cursor: encodeRaw("v1:0") + "="},
		{name: "offset overflow", cursor: encodeRaw("v1:999999999999999999999999999")},
		{name: "past end", cursor: encodeSessionListCursor(3)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := listStoredSessions(store, "/work/a", tc.cursor)
			if !errors.Is(err, errInvalidCursor) {
				t.Fatalf("error = %v, want errInvalidCursor", err)
			}
			if len(resp.Sessions) != 0 || resp.NextCursor != nil {
				t.Errorf("response = %+v, want empty response on invalid cursor", resp)
			}
		})
	}

	pageZero, err := listStoredSessions(store, "/work/a", encodeSessionListCursor(0))
	if err != nil {
		t.Fatalf("listStoredSessions(page zero) error = %v", err)
	}
	assertSessionIDs(t, sessionIDs(pageZero), []string{"one", "two"})
	if pageZero.NextCursor != nil {
		t.Errorf("page zero NextCursor = %q, want nil for short list", *pageZero.NextCursor)
	}

	atEnd, err := listStoredSessions(store, "/work/a", encodeSessionListCursor(2))
	if err != nil {
		t.Fatalf("listStoredSessions(offset at end) error = %v", err)
	}
	if len(atEnd.Sessions) != 0 || atEnd.NextCursor != nil {
		t.Errorf("offset-at-end response = %+v, want empty page", atEnd)
	}

	if _, err := listStoredSessions(nil, "/work/a", ""); err == nil {
		t.Error("listStoredSessions(nil store) error = nil, want error")
	}
}
