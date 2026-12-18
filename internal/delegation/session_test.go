package delegation

import (
	"fmt"
	"maps"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
)

func TestSessionStoreSaveGetUpdate(t *testing.T) {
	t.Parallel()

	store := NewSessionStore()
	initialConversation := []agent.Message{{Role: agent.MessageRoleUser, Content: "task"}}
	session := &ChildSession{
		Spec: Spec{AgentID: "child-1", Task: "delegate"},
		Request: agent.RunRequest{
			Limits: agent.Limits{MaxTurns: 3},
		},
		Conversation:  initialConversation,
		TurnCount:     1,
		TokenCount:    10,
		ToolCallCount: 2,
		TokenUsage:    TokenUsage{InputTokens: 1, CacheReadTokens: 2, CacheCreateTokens: 3, OutputTokens: 10},
	}

	store.Save(session)

	got, ok := store.Get("child-1")
	if !ok {
		t.Fatal("Get() returned false, want true")
	}
	if got != session {
		t.Fatal("Get() returned different session pointer")
	}

	updatedConversation := []agent.Message{{Role: agent.MessageRoleAssistant, Content: "done"}}
	store.Update("child-1", SessionUpdateParams{
		Conversation:  updatedConversation,
		TurnCount:     2,
		TokenCount:    20,
		ToolCallCount: 3,
		TokenUsage:    TokenUsage{InputTokens: 4, CacheReadTokens: 5, CacheCreateTokens: 6, OutputTokens: 20},
	})

	got, ok = store.Get("child-1")
	if !ok {
		t.Fatal("Get() after Update() returned false, want true")
	}
	if len(got.Conversation) != 1 || got.Conversation[0].Content != "done" {
		t.Fatalf("Conversation = %#v, want replacement conversation", got.Conversation)
	}
	if got.TurnCount != 3 {
		t.Fatalf("TurnCount = %d, want 3", got.TurnCount)
	}
	if got.TokenCount != 30 {
		t.Fatalf("TokenCount = %d, want 30", got.TokenCount)
	}
	if got.ToolCallCount != 5 {
		t.Fatalf("ToolCallCount = %d, want 5", got.ToolCallCount)
	}
	if got.FollowUpCount != 1 {
		t.Fatalf("FollowUpCount = %d, want 1", got.FollowUpCount)
	}
	wantCache := TokenUsage{InputTokens: 5, CacheReadTokens: 7, CacheCreateTokens: 9, OutputTokens: 30}
	if got.TokenUsage != wantCache {
		t.Fatalf("TokenUsage = %+v, want %+v (seeded plus update delta)", got.TokenUsage, wantCache)
	}
}

func TestSessionStoreGetUnknownID(t *testing.T) {
	t.Parallel()

	store := NewSessionStore()

	if _, ok := store.Get("missing"); ok {
		t.Fatal("Get() returned true for unknown id")
	}

	store.Update("missing", SessionUpdateParams{TurnCount: 1, TokenCount: 1, ToolCallCount: 1})

	if _, ok := store.Get("missing"); ok {
		t.Fatal("Get() returned true for unknown id after Update()")
	}
}

func TestSessionStoreConcurrentAccess(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()

	const sessionCount = 32
	const updatesPerSession = 8

	var saveWG sync.WaitGroup
	saveWG.Add(sessionCount)
	for i := range sessionCount {
		go func(i int) {
			defer saveWG.Done()
			store.Save(&ChildSession{
				Spec: Spec{
					AgentID: fmt.Sprintf("child-%d", i),
				},
			})
		}(i)
	}
	saveWG.Wait()

	var updateWG sync.WaitGroup
	updateWG.Add(sessionCount)
	for i := range sessionCount {
		go func(i int) {
			defer updateWG.Done()
			id := fmt.Sprintf("child-%d", i)
			for j := range updatesPerSession {
				store.Update(id, SessionUpdateParams{
					Conversation:  []agent.Message{{Role: agent.MessageRoleAssistant, Content: fmt.Sprintf("turn-%d", j)}},
					TurnCount:     1,
					TokenCount:    2,
					ToolCallCount: 3,
					TokenUsage:    TokenUsage{InputTokens: 4, CacheReadTokens: 5, CacheCreateTokens: 6, OutputTokens: 2},
				})
			}
		}(i)
	}
	updateWG.Wait()

	for i := range sessionCount {
		id := fmt.Sprintf("child-%d", i)
		session, ok := store.Get(id)
		if !ok {
			t.Fatalf("Get(%q) returned false, want true", id)
		}
		if session.TurnCount != updatesPerSession {
			t.Fatalf("TurnCount for %q = %d, want %d", id, session.TurnCount, updatesPerSession)
		}
		if session.TokenCount != updatesPerSession*2 {
			t.Fatalf("TokenCount for %q = %d, want %d", id, session.TokenCount, updatesPerSession*2)
		}
		if session.ToolCallCount != updatesPerSession*3 {
			t.Fatalf("ToolCallCount for %q = %d, want %d", id, session.ToolCallCount, updatesPerSession*3)
		}
		if session.FollowUpCount != updatesPerSession {
			t.Fatalf("FollowUpCount for %q = %d, want %d", id, session.FollowUpCount, updatesPerSession)
		}
		wantCache := TokenUsage{
			InputTokens:       updatesPerSession * 4,
			CacheReadTokens:   updatesPerSession * 5,
			CacheCreateTokens: updatesPerSession * 6,
			OutputTokens:      updatesPerSession * 2,
		}
		if session.TokenUsage != wantCache {
			t.Fatalf("TokenUsage for %q = %+v, want %+v", id, session.TokenUsage, wantCache)
		}
		if len(session.Conversation) != 1 {
			t.Fatalf("Conversation length for %q = %d, want 1", id, len(session.Conversation))
		}
	}
}

func TestSessionStore_Count(t *testing.T) {
	t.Parallel()

	store := NewSessionStore()
	if got, want := store.Count(), 0; got != want {
		t.Fatalf("Count() on empty store = %d, want %d", got, want)
	}

	store.Save(&ChildSession{Spec: Spec{AgentID: "a"}})
	if got, want := store.Count(), 1; got != want {
		t.Fatalf("Count() after one save = %d, want %d", got, want)
	}

	store.Save(&ChildSession{Spec: Spec{AgentID: "b"}})
	if got, want := store.Count(), 2; got != want {
		t.Fatalf("Count() after two saves = %d, want %d", got, want)
	}
}

func TestSessionStoreInvalidateTombstone(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	original := &ChildSession{
		Spec:         Spec{AgentID: "child-1", AgentType: AgentTypeCode},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "original"}},
		TurnCount:    1,
	}
	store.Save(original)
	if got, ok := store.Get("child-1"); !ok || got.Spec.AgentType != AgentTypeCode {
		t.Fatalf("saved Spec.AgentType = %q, %t, want %q, true", got.Spec.AgentType, ok, AgentTypeCode)
	}

	store.Invalidate("child-1")
	if got, ok := store.Get("child-1"); ok || got != nil {
		t.Fatalf("Get(child-1) after Invalidate = %#v, %t, want nil, false", got, ok)
	}
	if got := store.Count(); got != 0 {
		t.Fatalf("Count() after Invalidate = %d, want 0", got)
	}

	store.Update("child-1", SessionUpdateParams{TurnCount: 4, TokenCount: 5})
	store.Save(&ChildSession{
		Spec:      Spec{AgentID: "child-1"},
		TurnCount: 9,
	})
	if got, ok := store.Get("child-1"); ok || got != nil {
		t.Fatalf("Get(child-1) after tombstoned Update and Save = %#v, %t, want nil, false", got, ok)
	}
}

func TestSessionStoreWorktreeFromEnd(t *testing.T) {
	t.Parallel()

	t.Run("set preserve across update and clear", func(t *testing.T) {
		t.Parallel()
		store := NewSessionStore()
		store.Save(&ChildSession{Spec: Spec{AgentID: "child-1"}})

		fp := &worktreeFingerprint{Head: "abc123", Files: map[string]string{"a.txt": "deadbeef"}}
		store.SetWorktreeFromEnd("child-1", fp)
		got := store.WorktreeFromEnd("child-1")
		if got.state != worktreeFromEndKnown || got.fp.Head != fp.Head || !maps.Equal(got.fp.Files, fp.Files) {
			t.Fatalf("WorktreeFromEnd = %+v, want the stored fingerprint %+v", got, *fp)
		}

		store.Update("child-1", SessionUpdateParams{TurnCount: 1})
		if got := store.WorktreeFromEnd("child-1"); got.state != worktreeFromEndKnown || got.fp.Head != fp.Head {
			t.Fatalf("WorktreeFromEnd after Update = %+v, want preserved %+v", got, *fp)
		}

		store.SetWorktreeFromEnd("child-1", nil)
		if got := store.WorktreeFromEnd("child-1"); got.state != worktreeFromEndUnknown {
			t.Fatalf("WorktreeFromEnd after nil clear = %+v, want an unknown baseline", got)
		}
	})

	t.Run("missing session keeps no state", func(t *testing.T) {
		t.Parallel()
		store := NewSessionStore()

		store.SetWorktreeFromEnd("missing", &worktreeFingerprint{Head: "abc123"})
		store.Save(&ChildSession{Spec: Spec{AgentID: "missing"}})
		if _, ok := store.Get("missing"); !ok {
			t.Fatal("Get(missing) after Save returned false, want true")
		}
		if baseline := store.WorktreeFromEnd("missing"); baseline.state != worktreeFromEndNone {
			t.Fatalf("WorktreeFromEnd for previously missing session = %+v, want no baseline", baseline)
		}
	})

	t.Run("tombstoned session keeps no state", func(t *testing.T) {
		t.Parallel()
		store := NewSessionStore()
		store.Save(&ChildSession{Spec: Spec{AgentID: "child-1"}})
		store.Invalidate("child-1")

		store.SetWorktreeFromEnd("child-1", &worktreeFingerprint{Head: "abc123"})
		if got, ok := store.Get("child-1"); ok || got != nil {
			t.Fatalf("Get(child-1) after tombstoned SetWorktreeFromEnd = %#v, %t, want nil, false", got, ok)
		}
		if baseline := store.WorktreeFromEnd("child-1"); baseline.state != worktreeFromEndNone {
			t.Fatalf("WorktreeFromEnd for tombstoned session = %+v, want no baseline", baseline)
		}
		if store.Save(&ChildSession{Spec: Spec{AgentID: "child-1"}}) {
			t.Fatal("Save(child-1) after Invalidate returned true, want false")
		}
		if got, ok := store.Get("child-1"); ok || got != nil {
			t.Fatalf("Get(child-1) after resurrected Save = %#v, %t, want nil, false", got, ok)
		}
	})
}

// TestSessionStoreWorktreeFromEndConcurrentAccess guards the locked accessor:
// a follow-up reader must never race a run publishing its end baseline.
func TestSessionStoreWorktreeFromEndConcurrentAccess(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Save(&ChildSession{Spec: Spec{AgentID: "child-1"}})
	store.SetWorktreeFromEnd("child-1", &worktreeFingerprint{Head: "head-initial"})

	const workers = 4
	const iterations = 200
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range iterations {
				if i%2 == 0 {
					store.SetWorktreeFromEnd("child-1", &worktreeFingerprint{
						Head:  fmt.Sprintf("head-%d-%d", w, i),
						Files: map[string]string{"a.txt": fmt.Sprintf("digest-%d-%d", w, i)},
					})
					continue
				}
				store.SetWorktreeFromEnd("child-1", nil)
			}
		}()
	}
	for r := range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				baseline := store.WorktreeFromEnd("child-1")
				switch baseline.state {
				case worktreeFromEndUnknown:
				case worktreeFromEndKnown:
					if baseline.fp.Head == "" {
						t.Errorf("reader %d saw a known baseline with an empty head", r)
					}
				default:
					t.Errorf("reader %d saw baseline state %d, want known or unknown", r, baseline.state)
				}
			}
		}()
	}
	wg.Wait()

	store.SetWorktreeFromEnd("child-1", &worktreeFingerprint{Head: "final"})
	if got := store.WorktreeFromEnd("child-1"); got.state != worktreeFromEndKnown || got.fp.Head != "final" {
		t.Fatalf("final baseline = %+v, want known head final", got)
	}
}

func TestSessionStoreInvalidateUnknown(t *testing.T) {
	t.Parallel()
	store := NewSessionStore()
	store.Invalidate("missing")

	if store.Save(&ChildSession{Spec: Spec{AgentID: "missing"}}) {
		t.Fatal("Save(missing) after Invalidate returned true, want false")
	}
	if got, ok := store.Get("missing"); ok || got != nil {
		t.Fatalf("Get(missing) after tombstoned Save = %#v, %t, want nil, false", got, ok)
	}
	if store.Update("missing", SessionUpdateParams{TurnCount: 3}) {
		t.Fatal("Update(missing) after tombstoned Save returned true, want false")
	}
}
