package session

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
)

func TestStoreSetTitlePreservesRecordAndDoesNotCreateMissing(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetTitle("missing", "title"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("SetTitle missing error = %v, want fs.ErrNotExist", err)
	}
	if _, err := os.Stat(filepath.Join(store.dir, "missing.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing record stat error = %v, want fs.ErrNotExist", err)
	}
	entries, err := store.List()
	if err != nil || len(entries) != 0 {
		t.Fatalf("List() = %v, %v, want empty", entries, err)
	}

	before := time.Now().UTC().Add(-time.Minute)
	original := Session{
		ID: "record", CreatedAt: before, UpdatedAt: before, Title: "old", Model: "model",
		ThreadID: "thread", ProjectRoot: "/project", Mode: "plan",
		Lineage: agent.ConversationLineage{Generations: []agent.ConversationGeneration{{ID: 1, Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "keep"}}}}, NextGenerationID: 2},
	}
	if err := store.Save(original); err != nil {
		t.Fatal(err)
	}
	if err := store.SetTitle(original.ID, " one\n  two "); err != nil {
		t.Fatal(err)
	}
	got, err := store.Load(original.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "one two" || !got.UpdatedAt.After(before) {
		t.Errorf("title/time = %q, %v, want one two and updated time", got.Title, got.UpdatedAt)
	}
	if got.ThreadID != original.ThreadID || got.ProjectRoot != original.ProjectRoot || got.Mode != original.Mode || got.Model != original.Model || got.CreatedAt != original.CreatedAt || got.Lineage.Generations[0].Messages[0].Content != "keep" {
		t.Errorf("SetTitle changed other record fields: %+v", got)
	}
	entries, err = store.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].ID != original.ID || entries[0].Title != got.Title {
		t.Errorf("index entries = %+v, want one entry for %q titled %q", entries, original.ID, got.Title)
	}
}
