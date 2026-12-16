package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
)

func TestNewStore(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	if store == nil {
		t.Fatal("expected store, got nil")
	}

	stat, err := os.Stat(tmpDir)
	if err != nil || !stat.IsDir() {
		t.Fatalf("store directory not created: %v", err)
	}
}

func TestSaveAndLoad(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	lineage := agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{
				ID: 1,
				Messages: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "hello"},
					{Role: agent.MessageRoleAssistant, ProviderMetadata: &agent.MessageProviderMetadata{Codex: &agent.CodexMessageMetadata{
						ReasoningID: "reason_xyz",
						Blocks: []agent.CodexMessageBlock{
							{Kind: "message", Phase: "analysis", Text: "thinking"},
							{Kind: "message", Phase: "commentary", Text: "searching"},
							{Kind: "function_call", CallID: "call-1"},
							{Kind: "message", Phase: "final_answer", Text: "done"},
						},
					}}},
				},
			},
		},
		NextGenerationID: 2,
	}

	original := Session{
		ID:        "test-session-1",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
		Title:     "Test Session",
		Model:     "test-model",
		Group:     "run-123",
		Lineage:   lineage,
	}

	if err := store.Save(original); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := store.Load(original.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if loaded.ID != original.ID {
		t.Errorf("ID mismatch: got %q, want %q", loaded.ID, original.ID)
	}
	if loaded.Title != original.Title {
		t.Errorf("Title mismatch: got %q, want %q", loaded.Title, original.Title)
	}
	if loaded.Model != original.Model {
		t.Errorf("Model mismatch: got %q, want %q", loaded.Model, original.Model)
	}
	if loaded.Group != original.Group {
		t.Errorf("Group mismatch: got %q, want %q", loaded.Group, original.Group)
	}

	if len(loaded.Lineage.Generations) != len(original.Lineage.Generations) {
		t.Errorf("Lineage generations mismatch: got %d, want %d",
			len(loaded.Lineage.Generations), len(original.Lineage.Generations))
	}

	if loaded.Lineage.NextGenerationID != original.Lineage.NextGenerationID {
		t.Errorf("NextGenerationID mismatch: got %d, want %d",
			loaded.Lineage.NextGenerationID, original.Lineage.NextGenerationID)
	}

	gen := loaded.Lineage.Generations[0]
	if len(gen.Messages) != 2 || gen.Messages[0].Content != "hello" {
		t.Errorf("Message content mismatch: got %v, want user and assistant messages", gen.Messages)
	}
	codex := gen.Messages[1].ProviderMetadata.Codex
	wantBlocks := []agent.CodexMessageBlock{
		{Kind: "message", Phase: "analysis", Text: "thinking"},
		{Kind: "message", Phase: "commentary", Text: "searching"},
		{Kind: "function_call", CallID: "call-1"},
		{Kind: "message", Phase: "final_answer", Text: "done"},
	}
	if codex == nil || codex.ReasoningID != "reason_xyz" || !reflect.DeepEqual(codex.Blocks, wantBlocks) {
		t.Fatalf("loaded Codex metadata = %#v, want reasoning ID and ordered blocks %#v", codex, wantBlocks)
	}
}

func TestSaveAndLoadPreservesPromptCacheKey(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	original := Session{
		ID:             "test-session-cache-key",
		CreatedAt:      time.Now().UTC(),
		UpdatedAt:      time.Now().UTC(),
		Title:          "Test Session",
		Model:          "test-model",
		PromptCacheKey: "explicit-cache-key",
	}

	if err := store.Save(original); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := store.Load(original.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got, want := loaded.PromptCacheKey, "explicit-cache-key"; got != want {
		t.Errorf("PromptCacheKey mismatch: got %q, want %q", got, want)
	}
	if got, want := loaded.CacheKey(), "explicit-cache-key"; got != want {
		t.Errorf("CacheKey() mismatch: got %q, want %q", got, want)
	}
}

func TestLoadFallsBackToIDForRecordWrittenWithoutPromptCacheKey(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	// Simulate a session file written before the prompt_cache_key field
	// existed: no such key present in the JSON at all.
	legacy := map[string]any{
		"id":         "legacy-session",
		"created_at": time.Now().UTC(),
		"updated_at": time.Now().UTC(),
		"title":      "Legacy Session",
		"model":      "test-model",
		"lineage":    agent.ConversationLineage{},
	}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy session: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, "legacy-session.json"), data, 0o644); err != nil {
		t.Fatalf("write legacy session file: %v", err)
	}

	loaded, err := store.Load("legacy-session")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.PromptCacheKey != "" {
		t.Errorf("PromptCacheKey = %q, want empty for a record with no stored key", loaded.PromptCacheKey)
	}
	if got, want := loaded.CacheKey(), "legacy-session"; got != want {
		t.Errorf("CacheKey() = %q, want fallback to session ID %q", got, want)
	}
}

func TestSaveAndLoadPreservesBackendState(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	original := Session{
		ID:        "backend-state",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
		Title:     "Backend State",
		Model:     "test-model",
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{{
				ID:           1,
				Messages:     []agent.Message{{Role: agent.MessageRoleUser, Content: "hi"}},
				BackendState: json.RawMessage(`{"session":"abc"}`),
			}},
			NextGenerationID: 2,
		},
	}

	if err := store.Save(original); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := store.Load(original.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got, want := string(loaded.Lineage.Generations[0].BackendState), `{"session":"abc"}`; got != want {
		t.Errorf("loaded BackendState = %q, want %q", got, want)
	}
}

func TestLoadLegacyRecordWithoutBackendStateIsNil(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	// Record written before generations carried backend_state.
	legacy := `{"id":"legacy-lineage","created_at":"2026-10-10T00:00:00Z","updated_at":"2026-10-10T00:00:00Z","title":"Legacy","model":"test-model","lineage":{"generations":[{"id":1,"summary_prefix":null,"messages":[{"role":"user","content":"hi"}]}],"next_generation_id":2}}`
	if err := os.WriteFile(filepath.Join(tmpDir, "legacy-lineage.json"), []byte(legacy), 0o644); err != nil {
		t.Fatalf("write legacy session file: %v", err)
	}

	loaded, err := store.Load("legacy-lineage")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if got := loaded.Lineage.Generations[0].BackendState; got != nil {
		t.Errorf("legacy BackendState = %q, want nil", got)
	}
}

func TestSaveAndLoadPreservesToolCallTranscript(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	now := time.Now().UTC()
	original := Session{
		ID:        "tool-call-session",
		CreatedAt: now,
		UpdatedAt: now,
		Title:     "Tool Call Session",
		Model:     "test-model",
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{
				{
					ID: 1,
					Messages: []agent.Message{
						{Role: agent.MessageRoleUser, Content: "inspect the file"},
						{
							Role: agent.MessageRoleAssistant,
							ToolCalls: []agent.ToolCall{
								{ID: "call_1", Name: "read", Arguments: map[string]any{"path": "README.md"}},
							},
						},
						{Role: agent.MessageRoleTool, Content: "file contents", ToolCallID: "call_1", Name: "read"},
						{Role: agent.MessageRoleAssistant, Content: "done"},
					},
				},
			},
			NextGenerationID: 2,
		},
	}

	if err := store.Save(original); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := store.Load(original.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	got := loaded.Lineage.FullMessages()
	if len(got) != 4 {
		t.Fatalf("loaded conversation length = %d, want 4", len(got))
	}
	if got[1].Role != agent.MessageRoleAssistant {
		t.Fatalf("loaded assistant role = %q, want assistant", got[1].Role)
	}
	if len(got[1].ToolCalls) != 1 {
		t.Fatalf("loaded assistant tool calls = %#v, want 1 tool call", got[1].ToolCalls)
	}
	if got[1].ToolCalls[0].ID != "call_1" || got[1].ToolCalls[0].Name != "read" {
		t.Fatalf("loaded assistant tool call = %#v, want call_1/read", got[1].ToolCalls[0])
	}
	if got[1].ToolCalls[0].Arguments["path"] != "README.md" {
		t.Fatalf("loaded assistant tool call args = %#v, want path README.md", got[1].ToolCalls[0].Arguments)
	}
	if got[2].Role != agent.MessageRoleTool || got[2].ToolCallID != "call_1" {
		t.Fatalf("loaded tool result = %#v, want tool call id call_1", got[2])
	}
}

func TestSaveAndLoadPreservesToolMessageContents(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	now := time.Now().UTC()
	original := Session{
		ID:        "ingested-session",
		CreatedAt: now,
		UpdatedAt: now,
		Title:     "Ingested Session",
		Model:     "test-model",
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{
				{
					ID: 1,
					Messages: []agent.Message{
						{Role: agent.MessageRoleUser, Content: "inspect the file"},
						{Role: agent.MessageRoleTool, Content: "full read payload", ToolCallID: "call_1", Name: "read"},
						{Role: agent.MessageRoleTool, Content: "legacy payload", ToolCallID: "call_2", Name: "read"},
					},
				},
			},
			NextGenerationID: 2,
		},
	}

	if err := store.Save(original); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := store.Load(original.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	got := loaded.Lineage.FullMessages()
	if len(got) != 3 {
		t.Fatalf("loaded conversation length = %d, want 3", len(got))
	}
	if got[1].Content != "full read payload" || got[2].Content != "legacy payload" {
		t.Fatalf("loaded tool message contents = %q, %q; want persisted contents", got[1].Content, got[2].Content)
	}
}

func TestLoadLegacyConversationFallbackPreservesToolAndDelegationMessages(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	now := time.Now().UTC()
	payload := struct {
		ID           string          `json:"id"`
		CreatedAt    time.Time       `json:"created_at"`
		UpdatedAt    time.Time       `json:"updated_at"`
		Title        string          `json:"title"`
		Model        string          `json:"model"`
		Conversation []agent.Message `json:"conversation"`
	}{
		ID:        "legacy-session",
		CreatedAt: now,
		UpdatedAt: now,
		Title:     "Legacy Session",
		Model:     "test-model",
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "delegate and inspect"},
			{
				Role: agent.MessageRoleAssistant,
				ToolCalls: []agent.ToolCall{
					{ID: "call_1", Name: "delegate", Arguments: map[string]any{"task": "inspect README"}},
				},
			},
			{
				Role:       agent.MessageRoleTool,
				Name:       "delegate",
				ToolCallID: "call_1",
				Content:    "visible delegate output",
				Retention: &agent.MessageRetention{
					Kind:       "delegate_summary",
					AgentID:    "child-1",
					Status:     "complete",
					TurnCount:  3,
					TokenCount: 512,
				},
			},
			{Role: agent.MessageRoleAssistant, Content: "done"},
		},
	}

	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal legacy payload: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmpDir, payload.ID+sessionExt), data, 0o644); err != nil {
		t.Fatalf("write legacy session: %v", err)
	}

	loaded, err := store.Load(payload.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Group != "" {
		t.Fatalf("loaded legacy group = %q, want empty", loaded.Group)
	}

	got := loaded.Lineage.FullMessages()
	if got, want := len(got), 4; got != want {
		t.Fatalf("loaded conversation length = %d, want %d", got, want)
	}
	if len(got[1].ToolCalls) != 1 || got[1].ToolCalls[0].Name != "delegate" {
		t.Fatalf("loaded assistant tool call = %#v, want preserved delegate call", got[1].ToolCalls)
	}
	if got[2].ToolCallID != "call_1" || got[2].Name != "delegate" {
		t.Fatalf("loaded tool result = %#v, want preserved delegate result", got[2])
	}
	if got[2].Retention == nil {
		t.Fatal("loaded tool retention = nil, want preserved delegate retention")
	}
	if got, want := got[2].Retention.AgentID, "child-1"; got != want {
		t.Fatalf("loaded retention agent = %q, want %q", got, want)
	}
	if got, want := loaded.Lineage.NextGenerationID, 2; got != want {
		t.Fatalf("loaded next generation id = %d, want %d", got, want)
	}
}

func TestLineageMultiGeneration(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	lineage := agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{
				ID: 1,
				SummaryPrefix: []agent.Message{
					{Role: agent.MessageRoleSummary, Content: "prefix"},
				},
				Messages: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "msg1"},
				},
			},
			{
				ID: 2,
				SummaryPrefix: []agent.Message{
					{Role: agent.MessageRoleSummary, Content: "prefix2"},
				},
				Messages: []agent.Message{
					{Role: agent.MessageRoleUser, Content: "msg2"},
				},
			},
		},
		NextGenerationID: 3,
	}

	session := Session{
		ID:        "multi-gen-session",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
		Title:     "Multi Generation",
		Model:     "test-model",
		Lineage:   lineage,
	}

	if err := store.Save(session); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := store.Load(session.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}

	if len(loaded.Lineage.Generations) != 2 {
		t.Errorf("expected 2 generations, got %d", len(loaded.Lineage.Generations))
	}

	if loaded.Lineage.Generations[0].ID != 1 || loaded.Lineage.Generations[1].ID != 2 {
		t.Errorf("generation IDs mismatch")
	}

	if len(loaded.Lineage.Generations[1].SummaryPrefix) != 1 {
		t.Errorf("expected 1 summary prefix message, got %d",
			len(loaded.Lineage.Generations[1].SummaryPrefix))
	}
}

func TestList(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	sessions := []Session{
		{
			ID:        "session-1",
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC().Add(-2 * time.Second),
			Title:     "First",
			Model:     "model-1",
			Group:     "run-a",
			Lineage:   agent.ConversationLineage{},
		},
		{
			ID:        "session-2",
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC().Add(-1 * time.Second),
			Title:     "Second",
			Model:     "model-2",
			Group:     "run-b",
			Lineage:   agent.ConversationLineage{},
		},
		{
			ID:        "session-3",
			CreatedAt: time.Now().UTC(),
			UpdatedAt: time.Now().UTC(),
			Title:     "Third",
			Model:     "model-3",
			Group:     "run-c",
			Lineage:   agent.ConversationLineage{},
		},
	}

	for _, s := range sessions {
		if err := store.Save(s); err != nil {
			t.Fatalf("Save failed: %v", err)
		}
	}

	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}

	if len(entries) != 3 {
		t.Errorf("expected 3 entries, got %d", len(entries))
	}

	if entries[0].ID != "session-3" {
		t.Errorf("newest should be first, got %q", entries[0].ID)
	}
	if entries[0].Group != "run-c" {
		t.Errorf("newest group = %q, want %q", entries[0].Group, "run-c")
	}
	if entries[1].ID != "session-2" {
		t.Errorf("second newest should be second, got %q", entries[1].ID)
	}
	if entries[1].Group != "run-b" {
		t.Errorf("second newest group = %q, want %q", entries[1].Group, "run-b")
	}
	if entries[2].ID != "session-1" {
		t.Errorf("oldest should be last, got %q", entries[2].ID)
	}
	if entries[2].Group != "run-a" {
		t.Errorf("oldest group = %q, want %q", entries[2].Group, "run-a")
	}
}

func TestEvictionAt26Sessions(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	now := time.Now().UTC()
	for i := 0; i < 26; i++ {
		session := Session{
			ID:        fmt.Sprintf("session-%d", i),
			CreatedAt: now,
			UpdatedAt: now.Add(time.Duration(i) * time.Second),
			Title:     "Session",
			Model:     "test",
			Group:     "run-evict",
			Lineage:   agent.ConversationLineage{},
		}
		if err := store.Save(session); err != nil {
			t.Fatalf("Save failed at iteration %d: %v", i, err)
		}
	}

	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}

	if len(entries) != maxSessions {
		t.Errorf("expected %d sessions after eviction, got %d", maxSessions, len(entries))
	}

	oldest := entries[len(entries)-1]
	if oldest.ID == "session-0" {
		t.Error("oldest session (session-0) was not evicted")
	}
}

// fillStoreToCap saves maxSessions sessions whose UpdatedAt rises by one
// minute per index, so session-0 is the oldest and session-(maxSessions-1) the
// newest.
func fillStoreToCap(t *testing.T, store *Store) time.Time {
	t.Helper()
	base := time.Now().UTC().Add(-time.Hour)
	for i := range maxSessions {
		id := fmt.Sprintf("session-%d", i)
		session := Session{ID: id, CreatedAt: base, UpdatedAt: base.Add(time.Duration(i) * time.Minute)}
		if err := store.Save(session); err != nil {
			t.Fatalf("Save(%s) failed: %v", id, err)
		}
	}
	return base
}

// requireSessionFile checks whether the session JSON file for id exists.
func requireSessionFile(t *testing.T, store *Store, id string, wantExists bool) {
	t.Helper()
	path, err := safeSessionPath(store.dir, id)
	if err != nil {
		t.Fatalf("safeSessionPath(%s) failed: %v", id, err)
	}
	_, statErr := os.Stat(path)
	if exists := statErr == nil; exists != wantExists {
		t.Errorf("session file %s exists = %v, want %v (stat error: %v)", id, exists, wantExists, statErr)
	}
}

func TestSaveForkEviction(t *testing.T) {
	base := time.Now().UTC().Add(-time.Hour)
	// Fork timestamps are chosen relative to base so the fork sorts newest
	// (base+1h) or oldest (base-1m) in the index.
	tests := []struct {
		name        string
		forkUpdated time.Time
		parentID    string
		useForkSave bool
		wantEvicted string
		wantKept    []string
	}{
		{
			name:        "protects oldest parent",
			forkUpdated: base.Add(time.Hour),
			parentID:    "session-0",
			useForkSave: true,
			wantEvicted: "session-1",
			wantKept:    []string{"session-0", "fork"},
		},
		{
			name:        "plain save still evicts oldest",
			forkUpdated: base.Add(time.Hour),
			wantEvicted: "session-0",
			wantKept:    []string{"session-1", "fork"},
		},
		{
			name:        "empty parent behaves like save",
			forkUpdated: base.Add(time.Hour),
			parentID:    "",
			useForkSave: true,
			wantEvicted: "session-0",
			wantKept:    []string{"session-1", "fork"},
		},
		{
			name:        "unknown parent behaves like save",
			forkUpdated: base.Add(time.Hour),
			parentID:    "no-such-session",
			useForkSave: true,
			wantEvicted: "session-0",
			wantKept:    []string{"session-1", "fork"},
		},
		{
			name:        "protects fork when it is oldest",
			forkUpdated: base.Add(-time.Minute),
			parentID:    "session-5",
			useForkSave: true,
			wantEvicted: "session-0",
			wantKept:    []string{"fork", "session-5"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			store, err := NewStore(dir)
			if err != nil {
				t.Fatalf("NewStore failed: %v", err)
			}
			fillStoreToCap(t, store)

			fork := Session{ID: "fork", CreatedAt: tt.forkUpdated, UpdatedAt: tt.forkUpdated}
			if tt.useForkSave {
				if err := store.SaveFork(fork, tt.parentID); err != nil {
					t.Fatalf("SaveFork failed: %v", err)
				}
			} else if err := store.Save(fork); err != nil {
				t.Fatalf("Save failed: %v", err)
			}

			entries, err := store.List()
			if err != nil {
				t.Fatalf("List failed: %v", err)
			}
			if len(entries) != maxSessions {
				t.Errorf("index size = %d, want %d", len(entries), maxSessions)
			}

			requireSessionFile(t, store, tt.wantEvicted, false)
			for _, id := range tt.wantKept {
				requireSessionFile(t, store, id, true)
			}
		})
	}
}

// TestEvictOldestLockedKeepsProtectedSessions covers the case where every index
// entry is protected: the store keeps the excess instead of failing.
func TestEvictOldestLockedKeepsProtectedSessions(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	base := time.Now().UTC()
	protected := make([]string, 0, maxSessions+1)
	for i := range maxSessions + 1 {
		id := fmt.Sprintf("session-%d", i)
		protected = append(protected, id)
		store.index = append(store.index, IndexEntry{
			ID:        id,
			CreatedAt: base,
			UpdatedAt: base.Add(time.Duration(maxSessions-i) * time.Minute),
		})
	}

	if err := store.evictOldestLocked(protected); err != nil {
		t.Fatalf("evictOldestLocked failed: %v", err)
	}
	if len(store.index) != maxSessions+1 {
		t.Errorf("index size = %d, want %d (nothing evicted)", len(store.index), maxSessions+1)
	}
}

func TestDelete(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	session := Session{
		ID:        "delete-test",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
		Title:     "To Delete",
		Model:     "test",
		Group:     "run-delete",
		Lineage:   agent.ConversationLineage{},
	}

	if err := store.Save(session); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}

	if err := store.Delete(session.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}

	entries, err = store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected 0 entries after delete, got %d", len(entries))
	}

	sessionPath := filepath.Join(tmpDir, session.ID+sessionExt)
	if _, err := os.Stat(sessionPath); !os.IsNotExist(err) {
		t.Errorf("session file still exists: %v", err)
	}
}

func TestTitleFromPrompt(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "short prompt",
			input:    "hello world",
			expected: "hello world",
		},
		{
			name:     "long prompt",
			input:    "this is a very long prompt that exceeds eighty characters and should be truncated at the limit",
			expected: "this is a very long prompt that exceeds eighty characters and should be truncate",
		},
		{
			name:     "whitespace collapse",
			input:    "hello   world   how   are   you",
			expected: "hello world how are you",
		},
		{
			name:     "newlines and tabs",
			input:    "hello\n\n\tworld\r\n test",
			expected: "hello world test",
		},
		{
			name:     "exactly 80 chars",
			input:    "123456789012345678901234567890123456789012345678901234567890123456789012345678901",
			expected: "12345678901234567890123456789012345678901234567890123456789012345678901234567890",
		},
		{
			name:     "empty string",
			input:    "",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := TitleFromPrompt(tt.input)
			if result != tt.expected {
				t.Errorf("got %q, want %q", result, tt.expected)
			}
		})
	}
}

func TestConcurrentSaves(t *testing.T) {
	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	done := make(chan error, 5)
	now := time.Now().UTC()

	for i := 0; i < 5; i++ {
		go func(idx int) {
			session := Session{
				ID:        fmt.Sprintf("concurrent-%d", idx),
				CreatedAt: now,
				UpdatedAt: now.Add(time.Duration(idx) * time.Second),
				Title:     "Concurrent",
				Model:     "test",
				Group:     "run-concurrent",
				Lineage:   agent.ConversationLineage{},
			}
			done <- store.Save(session)
		}(i)
	}

	for i := 0; i < 5; i++ {
		if err := <-done; err != nil {
			t.Errorf("concurrent save %d failed: %v", i, err)
		}
	}

	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}

	if len(entries) != 5 {
		t.Errorf("expected 5 entries after concurrent saves, got %d", len(entries))
	}

	indexPath := filepath.Join(tmpDir, indexFile)
	if _, err := os.Stat(indexPath); err != nil {
		t.Errorf("index file not found: %v", err)
	}
}

func TestConcurrentSessionSavesLeaveNoTempFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}

	const savers = 8
	const id = "concurrent-shared"
	now := time.Now().UTC()
	done := make(chan error, savers)
	for i := range savers {
		go func(idx int) {
			done <- store.Save(Session{
				ID:        id,
				CreatedAt: now,
				UpdatedAt: now.Add(time.Duration(idx) * time.Second),
				Title:     fmt.Sprintf("save %d", idx),
				Model:     "test",
			})
		}(i)
	}
	for range savers {
		if err := <-done; err != nil {
			t.Errorf("concurrent save failed: %v", err)
		}
	}

	path := filepath.Join(dir, id+sessionExt)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var got Session
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("session file is not valid JSON: %v", err)
	}
	if got.ID != id {
		t.Errorf("ID = %q, want %q", got.ID, id)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	// Windows synthesizes mode bits from the read-only attribute.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", info.Mode().Perm())
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".tmp-") {
			t.Errorf("temp file left behind: %s", entry.Name())
		}
	}
}

func TestSaveRejectsInvalidSessionID(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	now := time.Now().UTC()
	tests := []string{
		"../other",
		".",
		"..",
		"",
		"path/to/file",
		"path\\to\\file",
	}

	for _, id := range tests {
		session := Session{
			ID:        id,
			CreatedAt: now,
			UpdatedAt: now,
			Title:     "Invalid",
			Model:     "test",
			Lineage:   agent.ConversationLineage{},
		}
		if err := store.Save(session); err == nil {
			t.Errorf("Save with ID %q expected error, got nil", id)
		}
	}
}

func TestLoadRejectsInvalidSessionID(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	tests := []string{
		"../other",
		".",
		"..",
		"",
		"path/to/file",
		"path\\to\\file",
	}

	for _, id := range tests {
		if _, err := store.Load(id); err == nil {
			t.Errorf("Load with ID %q expected error, got nil", id)
		}
	}
}

func TestDeleteRejectsInvalidSessionID(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	tests := []string{
		"../other",
		".",
		"..",
		"",
		"path/to/file",
		"path\\to\\file",
	}

	for _, id := range tests {
		if err := store.Delete(id); err == nil {
			t.Errorf("Delete with ID %q expected error, got nil", id)
		}
	}
}

// requireReservedIDError asserts that rejecting id reports a reserved id.
func requireReservedIDError(t *testing.T, call string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "reserved session id") {
		t.Errorf("%s error = %v, want reserved session id", call, err)
	}
}

func TestReservedSessionIDsRejected(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	now := time.Now().UTC()

	ids := []string{
		"index",             // dir/<id>.json is the index file
		indexFile,           // dir/<id> is the index file
		indexLockFile,       // dir/<id> is the index lock file
		"Index.JSON",        // case-insensitive filesystem
		"index.json ",       // Windows strips the trailing space
		"index.json.",       // Windows strips the trailing dot
		".tmp-index.json-x", // matches the index temp file sweep
		".tmp-a.json-b",     // matches another session's temp file sweep
		".TMP-session",      // temp prefix on a case-insensitive filesystem
	}
	for _, id := range ids {
		_, err := safeSessionPath(dir, id)
		requireReservedIDError(t, fmt.Sprintf("safeSessionPath(%q)", id), err)
		_, err = safeSessionDir(dir, id)
		requireReservedIDError(t, fmt.Sprintf("safeSessionDir(%q)", id), err)
		requireReservedIDError(t, fmt.Sprintf("Save(%q)", id), store.Save(Session{ID: id, CreatedAt: now, UpdatedAt: now}))
		_, err = store.Load(id)
		requireReservedIDError(t, fmt.Sprintf("Load(%q)", id), err)
		requireReservedIDError(t, fmt.Sprintf("Delete(%q)", id), store.Delete(id))
		_, err = store.HistoryPath(id)
		requireReservedIDError(t, fmt.Sprintf("HistoryPath(%q)", id), err)
		_, err = store.AppendHistory(id, "h\n", "c\n")
		requireReservedIDError(t, fmt.Sprintf("AppendHistory(%q)", id), err)
		_, err = store.ReadHistory(id)
		requireReservedIDError(t, fmt.Sprintf("ReadHistory(%q)", id), err)
	}
}

func TestReservedSessionIDsCannotRemoveStoreFiles(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	now := time.Now().UTC()
	if err := store.Save(Session{ID: "keep", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	for _, id := range []string{"index", indexFile, indexLockFile, ".tmp-index.json-x"} {
		requireReservedIDError(t, fmt.Sprintf("Delete(%q)", id), store.Delete(id))
	}
	for _, name := range []string{indexFile, indexLockFile} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("Delete removed %s: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".tmp-index.json-x"+sessionExt)); !os.IsNotExist(err) {
		t.Errorf("reserved id wrote a session file: %v", err)
	}
	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if got := indexIDs(entries); !slices.Equal(got, []string{"keep"}) {
		t.Errorf("List IDs = %v, want [keep]", got)
	}

	// The stable lock file still serialises a second store on the same directory.
	second, err := NewStore(dir)
	if err != nil {
		t.Fatalf("second NewStore failed: %v", err)
	}
	if err := second.Save(Session{ID: "keep-2", CreatedAt: now, UpdatedAt: now.Add(time.Minute)}); err != nil {
		t.Fatalf("second Save failed: %v", err)
	}
	checkIndexIDs(t, dir, store, []string{"keep-2", "keep"})
}

func TestSessionIDsSharingReservedPrefixesAllowed(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	now := time.Now().UTC()

	ids := []string{"indexes", "index-json", "index.json.bak", "index.json.lock.bak", "my.index.json", "my.index", "session.json", ".tmp", "x.tmp-y", ".tmpy"}
	for i, id := range ids {
		if err := store.Save(Session{ID: id, CreatedAt: now, UpdatedAt: now.Add(time.Duration(i) * time.Second)}); err != nil {
			t.Fatalf("Save(%q) failed: %v", id, err)
		}
		if _, err := store.Load(id); err != nil {
			t.Errorf("Load(%q) failed: %v", id, err)
		}
	}
	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(entries) != len(ids) {
		t.Errorf("List returned %d entries, want %d", len(entries), len(ids))
	}
}

func TestSaveLoadDeleteWithValidHexID(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	store, err := NewStore(tmpDir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	hexID := "abc123def456"
	now := time.Now().UTC()
	session := Session{
		ID:        hexID,
		CreatedAt: now,
		UpdatedAt: now,
		Title:     "Valid Hex",
		Model:     "test",
		Lineage:   agent.ConversationLineage{},
	}

	if err := store.Save(session); err != nil {
		t.Fatalf("Save with valid hex ID failed: %v", err)
	}

	loaded, err := store.Load(hexID)
	if err != nil {
		t.Fatalf("Load with valid hex ID failed: %v", err)
	}
	if loaded.ID != hexID {
		t.Errorf("loaded ID = %q, want %q", loaded.ID, hexID)
	}

	if err := store.Delete(hexID); err != nil {
		t.Fatalf("Delete with valid hex ID failed: %v", err)
	}

	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("expected 0 entries after delete, got %d", len(entries))
	}
}

func TestStorePermissionsAreOwnerOnly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows synthesizes mode bits from the read-only attribute, so owner-only modes are not observable")
	}
	dir := filepath.Join(t.TempDir(), "sessions")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Save(Session{ID: "abc", UpdatedAt: time.Now()}); err != nil {
		t.Fatalf("Save: %v", err)
	}
	for path, want := range map[string]os.FileMode{
		dir:                            0o700,
		filepath.Join(dir, "abc.json"): 0o600,
		filepath.Join(dir, indexFile):  0o600,
	} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatalf("stat %s: %v", path, err)
		}
		if st.Mode().Perm() != want {
			t.Errorf("%s mode = %o, want %o", path, st.Mode().Perm(), want)
		}
	}
}

func TestNewStoreTightensExistingPermissions(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	files := []string{"old.json", indexFile}
	for _, f := range files {
		content := "{}"
		if f == indexFile {
			content = "[]"
		}
		if err := os.WriteFile(filepath.Join(dir, f), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, f), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewStore(dir); err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Windows synthesizes mode bits from the read-only attribute.
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %o, want 700", st.Mode().Perm())
	}
	for _, f := range files {
		st, err := os.Stat(filepath.Join(dir, f))
		if err != nil {
			t.Fatal(err)
		}
		if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 600", f, st.Mode().Perm())
		}
	}
}

func TestSaveTightensStaleTmpFile(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(dir, "s1.json.tmp")
	if err := os.WriteFile(tmp, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(Session{ID: "s1", UpdatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(dir, "s1.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Windows synthesizes mode bits from the read-only attribute.
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %o, want 600", st.Mode().Perm())
	}
}

func TestLoadIndexDropsInvalidIDs(t *testing.T) {
	dir := t.TempDir()
	idx := `[{"id":"../evil"},{"id":""},{"id":"a/b"},{"id":"index.json"},{"id":"index.json.lock"},{"id":"index.json "},{"id":".tmp-index.json-x"},{"id":"good"}]`
	if err := os.WriteFile(filepath.Join(dir, indexFile), []byte(idx), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := store.List()
	if len(got) != 1 || got[0].ID != "good" {
		t.Errorf("index = %+v, want only [good]", got)
	}
}

func TestEvictionNeverDeletesOutsideStoreDir(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "victim.json")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Bypass loadIndex validation to exercise eviction's own guard.
	old := time.Now().Add(-100 * time.Hour)
	store.index = nil
	for i := 0; i < maxSessions; i++ {
		store.index = append(store.index, IndexEntry{ID: fmt.Sprintf("s%d", i), UpdatedAt: time.Now()})
	}
	store.index = append(store.index, IndexEntry{ID: "../victim", UpdatedAt: old}) // oldest, evicted last-in-slice
	store.mu.Lock()
	err = store.evictOldestLocked(nil)
	store.mu.Unlock()
	if err == nil {
		t.Error("expected error evicting invalid id")
	}
	if _, statErr := os.Stat(outside); statErr != nil {
		t.Errorf("outside file was removed: %v", statErr)
	}
}

func TestHistoryPathIsAbsoluteAndValidated(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	tests := []struct {
		name    string
		id      string
		wantErr bool
	}{
		{name: "valid", id: "abc123"},
		{name: "empty", id: "", wantErr: true},
		{name: "dot", id: ".", wantErr: true},
		{name: "dot dot", id: "..", wantErr: true},
		{name: "parent escape", id: "../victim", wantErr: true},
		{name: "nested", id: "a/b", wantErr: true},
		{name: "absolute", id: filepath.Join(dir, "victim"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := store.HistoryPath(tt.id)
			if tt.wantErr {
				if err == nil {
					t.Errorf("HistoryPath(%q) = %q, want error", tt.id, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("HistoryPath(%q) failed: %v", tt.id, err)
			}
			if want := filepath.Join(dir, tt.id, historyFile); got != want {
				t.Errorf("HistoryPath(%q) = %q, want %q", tt.id, got, want)
			}
		})
	}
}

func TestHistoryPathIsAbsoluteForRelativeStoreDir(t *testing.T) {
	t.Chdir(t.TempDir())
	store, err := NewStore("store")
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("Getwd failed: %v", err)
	}
	got, err := store.HistoryPath("abc123")
	if err != nil {
		t.Fatalf("HistoryPath failed: %v", err)
	}
	if want := filepath.Join(wd, "store", "abc123", historyFile); got != want {
		t.Errorf("HistoryPath() = %q, want %q", got, want)
	}
}

func TestAppendHistoryWritesHeaderOnceInOrder(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}

	const header = "HEADER\n"
	first, err := store.AppendHistory("history-order", header, "first\n")
	if err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}
	second, err := store.AppendHistory("history-order", header, "second\n")
	if err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}
	want, err := store.HistoryPath("history-order")
	if err != nil {
		t.Fatalf("HistoryPath failed: %v", err)
	}
	if first != want || second != want {
		t.Errorf("AppendHistory paths = %q, %q, want %q", first, second, want)
	}

	got, err := store.ReadHistory("history-order")
	if err != nil {
		t.Fatalf("ReadHistory failed: %v", err)
	}
	if wantText := header + "first\nsecond\n"; got != wantText {
		t.Errorf("ReadHistory() = %q, want %q", got, wantText)
	}
}

func TestAppendHistoryPermissions(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	path, err := store.AppendHistory("history-perms", "h\n", "c\n")
	if err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}

	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat session dir: %v", err)
	}
	// Windows synthesizes mode bits from the read-only attribute.
	if runtime.GOOS != "windows" && dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("session dir mode = %o, want 700", dirInfo.Mode().Perm())
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat history file: %v", err)
	}
	if runtime.GOOS != "windows" && fileInfo.Mode().Perm() != 0o600 {
		t.Errorf("history file mode = %o, want 600", fileInfo.Mode().Perm())
	}
}

// writeLooseHistory creates the archive for id with the 0755 directory and 0644
// file modes that older versions produced, then returns its path.
func writeLooseHistory(t *testing.T, store *Store, id, content string) string {
	t.Helper()
	path, err := store.HistoryPath(id)
	if err != nil {
		t.Fatalf("HistoryPath failed: %v", err)
	}
	dir := filepath.Dir(path)
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatalf("mkdir session dir: %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatalf("chmod session dir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write history file: %v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("chmod history file: %v", err)
	}
	return path
}

func TestAppendHistoryTightensExistingModes(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	path := writeLooseHistory(t, store, "history-loose", "HEADER\nold\n")

	if _, err := store.AppendHistory("history-loose", "HEADER\n", "new\n"); err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}

	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat session dir: %v", err)
	}
	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat history file: %v", err)
	}
	// Windows synthesizes mode bits from the read-only attribute.
	if runtime.GOOS != "windows" {
		if dirInfo.Mode().Perm() != 0o700 {
			t.Errorf("session dir mode = %o, want 700", dirInfo.Mode().Perm())
		}
		if fileInfo.Mode().Perm() != 0o600 {
			t.Errorf("history file mode = %o, want 600", fileInfo.Mode().Perm())
		}
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read history file: %v", err)
	}
	if want := "HEADER\nold\nnew\n"; string(got) != want {
		t.Errorf("history file = %q, want %q", got, want)
	}
}

// AppendHistory must still append when chmod fails on the directory or the
// open archive, and must log a warning for each failure. Both chmod calls must
// run before the write, so the archive still holds its old content when either
// is called. Not parallel: the test swaps the chmod and fchmod seams and the
// process-wide default slog logger.
func TestAppendHistoryChmodFailureStillAppends(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	const existing = "HEADER\nfirst\n"
	path := writeLooseHistory(t, store, "chmod-fail", existing)
	sessionDir := filepath.Dir(path)

	var logs bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	origChmod, origFchmod := chmod, fchmod
	t.Cleanup(func() { chmod, fchmod = origChmod, origFchmod })
	var calls []string
	// assertOldContent checks that the archive is unmodified when call runs.
	assertOldContent := func(call string) {
		got, err := os.ReadFile(path)
		if err != nil {
			t.Errorf("read history before %s: %v", call, err)
		} else if string(got) != existing {
			t.Errorf("history before %s = %q, want old content %q", call, got, existing)
		}
	}
	chmod = func(name string, mode os.FileMode) error {
		calls = append(calls, "chmod")
		if name != sessionDir || mode != dirMode {
			t.Errorf("chmod(%q, %o), want chmod(%q, %o)", name, mode, sessionDir, dirMode)
		}
		assertOldContent("chmod")
		return os.ErrPermission
	}
	fchmod = func(f *os.File, mode os.FileMode) error {
		calls = append(calls, "fchmod")
		if f.Name() != path || mode != fileMode {
			t.Errorf("fchmod(%q, %o), want fchmod(%q, %o)", f.Name(), mode, path, fileMode)
		}
		assertOldContent("fchmod")
		return os.ErrPermission
	}

	if _, err := store.AppendHistory("chmod-fail", "HEADER\n", "second\n"); err != nil {
		t.Fatalf("AppendHistory with failing chmod = %v, want append to succeed", err)
	}
	if want := []string{"chmod", "fchmod"}; !slices.Equal(calls, want) {
		t.Errorf("chmod calls = %v, want %v", calls, want)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read history file: %v", err)
	}
	if want := existing + "second\n"; string(got) != want {
		t.Errorf("history file = %q, want %q", got, want)
	}

	// Decode the JSON records rather than matching text, so the check does not
	// depend on how a handler quotes paths that contain spaces.
	warnings := map[string]map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(logs.Bytes()))
	for dec.More() {
		var rec map[string]any
		if err := dec.Decode(&rec); err != nil {
			t.Fatalf("decode log record: %v; logs = %q", err, logs.String())
		}
		if msg, ok := rec["msg"].(string); ok {
			warnings[msg] = rec
		}
	}
	for _, w := range []struct{ msg, attr, value string }{
		{"session store: cannot tighten session directory permissions", "dir", sessionDir},
		{"session store: cannot tighten history file permissions", "file", path},
	} {
		rec, ok := warnings[w.msg]
		if !ok {
			t.Errorf("no log record with msg %q; logs = %q", w.msg, logs.String())
			continue
		}
		if rec["level"] != "WARN" || rec[w.attr] != w.value || rec["error"] != os.ErrPermission.Error() {
			t.Errorf("record %q = %v, want level WARN, %s %q, error %q", w.msg, rec, w.attr, w.value, os.ErrPermission.Error())
		}
	}
}

func TestReadHistoryMissingPreservesErrNotExist(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	if _, err := store.ReadHistory("never-archived"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ReadHistory error = %v, want os.ErrNotExist", err)
	}
}

func TestHistoryRejectsEscapingSessionIDs(t *testing.T) {
	root := t.TempDir()
	store, err := NewStore(filepath.Join(root, "sessions"))
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	outside := filepath.Join(root, "victim")
	if err := os.MkdirAll(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	victimFile := filepath.Join(outside, historyFile)
	if err := os.WriteFile(victimFile, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"", ".", "..", "../victim", outside} {
		if _, err := store.HistoryPath(id); err == nil {
			t.Errorf("HistoryPath(%q) accepted invalid id", id)
		}
		if _, err := store.AppendHistory(id, "h\n", "c\n"); err == nil {
			t.Errorf("AppendHistory(%q) accepted invalid id", id)
		}
		if _, err := store.ReadHistory(id); err == nil {
			t.Errorf("ReadHistory(%q) accepted invalid id", id)
		}
		if err := store.Delete(id); err == nil {
			t.Errorf("Delete(%q) accepted invalid id", id)
		}
	}

	got, err := os.ReadFile(victimFile)
	if err != nil || string(got) != "keep" {
		t.Errorf("victim history changed: contents %q, err %v", got, err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Errorf("victim directory removed: %v", err)
	}
}

func TestDeleteRemovesSessionHistoryDirectory(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	now := time.Now().UTC()
	if err := store.Save(Session{ID: "delete-history", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	path, err := store.AppendHistory("delete-history", "h\n", "c\n")
	if err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}

	if err := store.Delete("delete-history"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Errorf("session history directory still exists: %v", err)
	}
}

func TestEvictionRemovesSessionHistoryDirectory(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	base := time.Now().UTC().Add(-time.Hour)
	for i := range maxSessions + 1 {
		id := fmt.Sprintf("session-%d", i)
		if err := store.Save(Session{ID: id, CreatedAt: base, UpdatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatalf("Save(%s) failed: %v", id, err)
		}
		if _, err := store.AppendHistory(id, "h\n", "c\n"); err != nil {
			t.Fatalf("AppendHistory(%s) failed: %v", id, err)
		}
	}

	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(entries) != maxSessions {
		t.Fatalf("expected %d sessions after eviction, got %d", maxSessions, len(entries))
	}

	oldestPath, err := store.HistoryPath("session-0")
	if err != nil {
		t.Fatalf("HistoryPath failed: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(oldestPath)); !os.IsNotExist(err) {
		t.Errorf("evicted session history directory still exists: %v", err)
	}
	keptPath, err := store.HistoryPath("session-1")
	if err != nil {
		t.Fatalf("HistoryPath failed: %v", err)
	}
	if _, err := os.Stat(keptPath); err != nil {
		t.Errorf("retained session history missing: %v", err)
	}
}

// failHistoryRemoval makes removeAll return err until the returned restore
// function runs. restore also runs on test cleanup, so calling it twice is safe.
func failHistoryRemoval(t *testing.T, err error) (restore func()) {
	t.Helper()
	orig := removeAll
	restore = func() { removeAll = orig }
	t.Cleanup(restore)
	removeAll = func(string) error { return err }
	return restore
}

// checkIndexIDs checks that the live store and a reload from dir both list
// exactly want, in order.
func checkIndexIDs(t *testing.T, dir string, store *Store, want []string) {
	t.Helper()
	reloaded, err := NewStore(dir)
	if err != nil {
		t.Fatalf("reload NewStore failed: %v", err)
	}
	for _, s := range []*Store{store, reloaded} {
		entries, err := s.List()
		if err != nil {
			t.Fatalf("List failed: %v", err)
		}
		got := make([]string, 0, len(entries))
		for _, e := range entries {
			got = append(got, e.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("index IDs = %v, want %v", got, want)
		}
	}
}

func TestDeleteHistoryRemovalFailureRemovesJSONAndKeepsArchive(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	now := time.Now().UTC()
	if err := store.Save(Session{ID: "keep-history", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	archivePath, err := store.AppendHistory("keep-history", "h\n", "c\n")
	if err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}

	errRemove := errors.New("simulated removal failure")
	restore := failHistoryRemoval(t, errRemove)
	if err := store.Delete("keep-history"); !errors.Is(err, errRemove) {
		t.Fatalf("Delete error = %v, want history removal failure", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep-history"+sessionExt)); !os.IsNotExist(err) {
		t.Errorf("session file still exists after failed Delete: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(archivePath)); err != nil {
		t.Errorf("archive removed though history removal failed: %v", err)
	}
	checkIndexIDs(t, dir, store, nil)

	restore()
	if err := store.Delete("keep-history"); err != nil {
		t.Fatalf("retry Delete failed: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(archivePath)); !os.IsNotExist(err) {
		t.Errorf("archive still exists after retry: %v", err)
	}
}

func TestFinishRemovalJoinsHistoryAndIndexSaveErrors(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	now := time.Now().UTC()
	if err := store.Save(Session{ID: "both-fail", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	if _, err := store.AppendHistory("both-fail", "h\n", "c\n"); err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}

	// Delete removes the session file before calling finishRemovalLocked, but it
	// also reloads the index first, and a directory at index.json fails that
	// reload. Call finishRemovalLocked directly with the JSON file already gone.
	if err := os.Remove(filepath.Join(dir, "both-fail"+sessionExt)); err != nil {
		t.Fatalf("remove session file: %v", err)
	}

	// Replacing index.json with a directory makes the index save fail.
	indexPath := filepath.Join(dir, indexFile)
	if err := os.Remove(indexPath); err != nil {
		t.Fatalf("remove index: %v", err)
	}
	if err := os.Mkdir(indexPath, 0o700); err != nil {
		t.Fatalf("create index directory: %v", err)
	}

	errRemove := errors.New("simulated removal failure")
	failHistoryRemoval(t, errRemove)
	store.mu.Lock()
	err = store.finishRemovalLocked("both-fail", filepath.Join(dir, "both-fail"))
	store.mu.Unlock()
	if !errors.Is(err, errRemove) {
		t.Errorf("finishRemovalLocked error = %v, want history removal failure", err)
	}
	if err == nil || !strings.Contains(err.Error(), "save index") {
		t.Errorf("finishRemovalLocked error = %v, want index save failure", err)
	}
}

func TestEvictionHistoryRemovalFailureRemovesJSONAndKeepsArchive(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	base := time.Now().UTC().Add(-time.Hour)
	for i := range maxSessions {
		id := fmt.Sprintf("session-%d", i)
		if err := store.Save(Session{ID: id, CreatedAt: base, UpdatedAt: base.Add(time.Duration(i) * time.Minute)}); err != nil {
			t.Fatalf("Save(%s) failed: %v", id, err)
		}
	}
	archivePath, err := store.AppendHistory("session-0", "h\n", "c\n")
	if err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}

	// Newest first: the overflow session, then session-24 down to session-1.
	want := []string{"session-overflow"}
	for i := maxSessions - 1; i >= 1; i-- {
		want = append(want, fmt.Sprintf("session-%d", i))
	}

	errRemove := errors.New("simulated removal failure")
	restore := failHistoryRemoval(t, errRemove)
	overflow := Session{ID: "session-overflow", CreatedAt: base, UpdatedAt: base.Add(time.Hour)}
	if err := store.Save(overflow); !errors.Is(err, errRemove) {
		t.Fatalf("Save error = %v, want history removal failure", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "session-0"+sessionExt)); !os.IsNotExist(err) {
		t.Errorf("evicted session file still exists: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(archivePath)); err != nil {
		t.Errorf("evicted session archive removed though history removal failed: %v", err)
	}
	checkIndexIDs(t, dir, store, want)

	// The next save evicts one more session, so session-1 becomes the oldest.
	restore()
	next := Session{ID: "session-next", CreatedAt: base, UpdatedAt: base.Add(2 * time.Hour)}
	if err := store.Save(next); err != nil {
		t.Fatalf("Save after recovery failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "session-1"+sessionExt)); !os.IsNotExist(err) {
		t.Errorf("session-1 file still exists after recovery eviction: %v", err)
	}
	wantAfter := append([]string{"session-next"}, want[:len(want)-1]...)
	checkIndexIDs(t, dir, store, wantAfter)
}

func TestNewStoreSurvivesChmodFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "old.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := chmod
	t.Cleanup(func() { chmod = orig })
	chmod = func(string, os.FileMode) error { return os.ErrPermission }

	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore with failing chmod = %v, want best-effort success", err)
	}
	if store == nil {
		t.Fatal("NewStore returned nil store")
	}
}

func TestSecureExistingFilesOnlyTouchesSessionJSON(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows synthesizes mode bits from the read-only attribute, so secured modes are not observable")
	}
	dir := t.TempDir()
	for _, name := range []string{"a.json", "b.json.tmp", "c.jsonl", "d.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	secureExistingFiles(dir)
	want := map[string]os.FileMode{"a.json": 0o600, "b.json.tmp": 0o600, "c.jsonl": 0o644, "d.txt": 0o644}
	for name, mode := range want {
		st, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != mode {
			t.Errorf("%s mode = %o, want %o", name, st.Mode().Perm(), mode)
		}
	}
}

// saveThreadSession saves a session in threadID, stamped at updatedAt.
func saveThreadSession(t *testing.T, store *Store, id, threadID string, updatedAt time.Time) {
	t.Helper()
	session := Session{ID: id, CreatedAt: updatedAt, UpdatedAt: updatedAt, ThreadID: threadID}
	if err := store.Save(session); err != nil {
		t.Fatalf("Save(%s) failed: %v", id, err)
	}
}

// recordKeys returns the JSON object keys stored in the session file for id.
func recordKeys(t *testing.T, dir, id string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, id+sessionExt))
	if err != nil {
		t.Fatalf("read record %s: %v", id, err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		t.Fatalf("unmarshal record %s: %v", id, err)
	}
	return keys
}

func TestSaveAndLoadPreservesThreadMetadata(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	now := time.Now().UTC()
	session := Session{
		ID:          "thread-member",
		CreatedAt:   now,
		UpdatedAt:   now,
		ThreadID:    "thread-1",
		ProjectRoot: "/work/project",
	}
	if err := store.Save(session); err != nil {
		t.Fatalf("Save failed: %v", err)
	}

	loaded, err := store.Load(session.ID)
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.ThreadID != "thread-1" {
		t.Errorf("loaded ThreadID = %q, want %q", loaded.ThreadID, "thread-1")
	}
	if loaded.ProjectRoot != "/work/project" {
		t.Errorf("loaded ProjectRoot = %q, want %q", loaded.ProjectRoot, "/work/project")
	}

	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	if entries[0].ThreadID != "thread-1" {
		t.Errorf("index ThreadID = %q, want %q", entries[0].ThreadID, "thread-1")
	}
	if entries[0].ProjectRoot != "/work/project" {
		t.Errorf("index ProjectRoot = %q, want %q", entries[0].ProjectRoot, "/work/project")
	}

	for _, key := range []string{"thread_id", "project_root"} {
		if _, ok := recordKeys(t, dir, session.ID)[key]; !ok {
			t.Errorf("record has no %q key", key)
		}
	}

	// A record without thread metadata keeps the pre-change JSON shape.
	plain := Session{ID: "plain", CreatedAt: now, UpdatedAt: now}
	if err := store.Save(plain); err != nil {
		t.Fatalf("Save(plain) failed: %v", err)
	}
	keys := recordKeys(t, dir, plain.ID)
	for _, key := range []string{"thread_id", "project_root"} {
		if _, ok := keys[key]; ok {
			t.Errorf("record without metadata has %q key", key)
		}
	}
}

func TestLegacyRecordIsItsOwnThread(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	const legacy = `{"id":"legacy-thread","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z","title":"old","model":"m"}`
	if err := os.WriteFile(filepath.Join(dir, "legacy-thread"+sessionExt), []byte(legacy), fileMode); err != nil {
		t.Fatalf("write legacy record: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, indexFile), []byte("["+legacy+"]"), fileMode); err != nil {
		t.Fatalf("write legacy index: %v", err)
	}

	loaded, err := store.Load("legacy-thread")
	if err != nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.ThreadID != "" || loaded.ProjectRoot != "" {
		t.Errorf("legacy metadata = (%q, %q), want empty", loaded.ThreadID, loaded.ProjectRoot)
	}

	removed, err := store.DeleteThread("legacy-thread")
	if err != nil {
		t.Fatalf("DeleteThread failed: %v", err)
	}
	if removed != 1 {
		t.Errorf("DeleteThread removed = %d, want 1", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "legacy-thread"+sessionExt)); !os.IsNotExist(err) {
		t.Errorf("legacy record still exists: %v", err)
	}
	checkIndexIDs(t, dir, store, nil)
}

func TestDeleteThreadRemovesAllThreadMembers(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	base := time.Now().UTC().Add(-time.Hour)
	saveThreadSession(t, store, "member-a", "thread-1", base)
	saveThreadSession(t, store, "member-b", "thread-1", base.Add(time.Second))
	// A legacy record whose own ID is the thread ID is a member too.
	saveThreadSession(t, store, "thread-1", "", base.Add(2*time.Second))
	saveThreadSession(t, store, "other-thread", "thread-2", base.Add(3*time.Second))
	saveThreadSession(t, store, "thread-10", "thread-10", base.Add(4*time.Second))
	saveThreadSession(t, store, "unrelated", "", base.Add(5*time.Second))

	archive, err := store.AppendHistory("member-a", "h\n", "c\n")
	if err != nil {
		t.Fatalf("AppendHistory failed: %v", err)
	}

	removed, err := store.DeleteThread("thread-1")
	if err != nil {
		t.Fatalf("DeleteThread failed: %v", err)
	}
	if removed != 3 {
		t.Errorf("DeleteThread removed = %d, want 3", removed)
	}

	for _, id := range []string{"member-a", "member-b", "thread-1"} {
		if _, err := os.Stat(filepath.Join(dir, id+sessionExt)); !os.IsNotExist(err) {
			t.Errorf("thread member %s still exists: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Dir(archive)); !os.IsNotExist(err) {
		t.Errorf("thread member history directory still exists: %v", err)
	}

	// Newest first: the retained records only, in their saved order.
	checkIndexIDs(t, dir, store, []string{"unrelated", "thread-10", "other-thread"})
	for _, id := range []string{"unrelated", "thread-10", "other-thread"} {
		if _, err := os.Stat(filepath.Join(dir, id+sessionExt)); err != nil {
			t.Errorf("unrelated record %s missing: %v", id, err)
		}
	}

	entries, err := store.List()
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	for _, entry := range entries {
		if entry.ID == "other-thread" && entry.ThreadID != "thread-2" {
			t.Errorf("other-thread ThreadID = %q, want %q", entry.ThreadID, "thread-2")
		}
	}
}

func TestDeleteThreadMissingOrEmptyThread(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	saveThreadSession(t, store, "kept", "thread-1", time.Now().UTC())

	removed, err := store.DeleteThread("thread-unknown")
	if err != nil {
		t.Fatalf("DeleteThread(unknown) failed: %v", err)
	}
	if removed != 0 {
		t.Errorf("DeleteThread(unknown) removed = %d, want 0", removed)
	}

	removed, err = store.DeleteThread("")
	if err == nil || !strings.Contains(err.Error(), "empty thread id") {
		t.Fatalf("DeleteThread(empty) error = %v, want empty thread id error", err)
	}
	if removed != 0 {
		t.Errorf("DeleteThread(empty) removed = %d, want 0", removed)
	}
	checkIndexIDs(t, dir, store, []string{"kept"})
}

func TestDeleteThreadReportsHistoryRemovalFailure(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	base := time.Now().UTC().Add(-time.Hour)
	saveThreadSession(t, store, "member-a", "thread-1", base)
	saveThreadSession(t, store, "member-b", "thread-1", base.Add(time.Second))
	for _, id := range []string{"member-a", "member-b"} {
		if _, err := store.AppendHistory(id, "h\n", "c\n"); err != nil {
			t.Fatalf("AppendHistory(%s) failed: %v", id, err)
		}
	}

	errRemove := errors.New("simulated removal failure")
	failHistoryRemoval(t, errRemove)
	removed, err := store.DeleteThread("thread-1")
	if !errors.Is(err, errRemove) {
		t.Fatalf("DeleteThread error = %v, want history removal failure", err)
	}
	if removed != 2 {
		t.Errorf("DeleteThread removed = %d, want 2", removed)
	}
	checkIndexIDs(t, dir, store, nil)
}

func TestDeleteThreadKeepsRecordWhoseFileRemovalFails(t *testing.T) {
	dir := t.TempDir()
	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	base := time.Now().UTC().Add(-time.Hour)
	saveThreadSession(t, store, "stuck", "thread-1", base)
	saveThreadSession(t, store, "removable", "thread-1", base.Add(time.Second))

	// A non-empty directory at the session path makes os.Remove fail.
	stuckPath := filepath.Join(dir, "stuck"+sessionExt)
	if err := os.Remove(stuckPath); err != nil {
		t.Fatalf("remove session file: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(stuckPath, "blocker"), 0o700); err != nil {
		t.Fatalf("create blocking directory: %v", err)
	}

	removed, err := store.DeleteThread("thread-1")
	if err == nil || !strings.Contains(err.Error(), "delete session file") {
		t.Fatalf("DeleteThread error = %v, want session file removal failure", err)
	}
	if removed != 1 {
		t.Errorf("DeleteThread removed = %d, want 1", removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "removable"+sessionExt)); !os.IsNotExist(err) {
		t.Errorf("removable member still exists: %v", err)
	}
	// The index keeps the record whose file is still present.
	checkIndexIDs(t, dir, store, []string{"stuck"})
}
