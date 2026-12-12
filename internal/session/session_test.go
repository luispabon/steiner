package session

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/luispabon/steiner/internal/agent"
)

func TestFork(t *testing.T) {
	tests := []struct {
		name          string
		originalTitle string
		expectedTitle string
	}{
		{
			name:          "basic fork",
			originalTitle: "My Conversation",
			expectedTitle: "Fork of: My Conversation",
		},
		{
			name:          "fork with long title truncation",
			originalTitle: "This is a very long conversation title that should be truncated to eighty characters in total",
			expectedTitle: "Fork of: This is a very long conversation title that should be truncated to eigh",
		},
		{
			name:          "fork with empty title",
			originalTitle: "",
			expectedTitle: "Fork of:",
		},
		{
			name:          "fork with whitespace collapse",
			originalTitle: "Title  with   multiple    spaces",
			expectedTitle: "Fork of: Title with multiple spaces",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			originalLineage := agent.ConversationLineage{
				Generations: []agent.ConversationGeneration{
					{
						ID:            1,
						SummaryPrefix: nil,
						Messages:      []agent.Message{{Role: "user", Content: "Hello"}},
					},
				},
				NextGenerationID: 2,
			}

			original := Session{
				ID:        "original-id-123",
				CreatedAt: time.Now().UTC().Add(-time.Hour),
				UpdatedAt: time.Now().UTC().Add(-time.Hour),
				Title:     tt.originalTitle,
				Model:     "gpt-4",
				Group:     "run-123",
				Lineage:   originalLineage,
			}

			forked, err := Fork(original)
			if err != nil {
				t.Fatalf("Fork failed: %v", err)
			}

			// Check ID is different
			if forked.ID == original.ID {
				t.Errorf("forked ID should be different from original, got same ID: %s", forked.ID)
			}

			// Check ID is valid hex
			if len(forked.ID) != 32 {
				t.Errorf("forked ID should be 32 hex chars, got %d: %s", len(forked.ID), forked.ID)
			}

			// Check model is same
			if forked.Model != original.Model {
				t.Errorf("forked model should match original, got %s want %s", forked.Model, original.Model)
			}
			if forked.Group != original.Group {
				t.Errorf("forked group should match original, got %q want %q", forked.Group, original.Group)
			}

			// Check title follows fork pattern
			if forked.Title != tt.expectedTitle {
				t.Errorf("forked title mismatch, got %q want %q", forked.Title, tt.expectedTitle)
			}

			// Check timestamps are fresh
			if forked.CreatedAt.Before(original.UpdatedAt) {
				t.Errorf("forked CreatedAt should be after original UpdatedAt")
			}
			if forked.UpdatedAt.Before(original.UpdatedAt) {
				t.Errorf("forked UpdatedAt should be after original UpdatedAt")
			}

			// Check lineage content is equivalent
			if len(forked.Lineage.Generations) != len(original.Lineage.Generations) {
				t.Errorf("forked lineage should have same number of generations, got %d want %d",
					len(forked.Lineage.Generations), len(original.Lineage.Generations))
			}

			// Verify lineage independence: mutate original's lineage
			original.Lineage.NextGenerationID = 999
			if forked.Lineage.NextGenerationID == 999 {
				t.Errorf("forked lineage should not be affected by original mutation")
			}
		})
	}
}

func TestForkLineageIndependence(t *testing.T) {
	// Create original session with a generation containing messages
	originalLineage := agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{
				ID:            1,
				SummaryPrefix: nil,
				Messages: []agent.Message{
					{Role: "user", Content: "First message"},
					{Role: "assistant", Content: "First response"},
				},
			},
			{
				ID:            2,
				SummaryPrefix: []agent.Message{{Role: "system", Content: "Summary"}},
				Messages: []agent.Message{
					{Role: "user", Content: "Second message"},
				},
			},
		},
		NextGenerationID: 3,
	}

	original := Session{
		ID:        "original",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
		Title:     "Original",
		Model:     "gpt-4",
		Lineage:   originalLineage,
	}

	forked, err := Fork(original)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}

	// Verify only the latest generation is kept
	if len(forked.Lineage.Generations) != 1 {
		t.Fatalf("forked lineage should have 1 generation, got %d", len(forked.Lineage.Generations))
	}

	// Mutate original's latest generation
	original.Lineage.Generations[1].Messages[0].Content = "MUTATED"

	// Verify fork is unaffected
	if forked.Lineage.Generations[0].Messages[0].Content != "Second message" {
		t.Errorf("forked lineage was affected by original mutation, got %q",
			forked.Lineage.Generations[0].Messages[0].Content)
	}
}

func TestForkDeepCopiesBackendState(t *testing.T) {
	parent := Session{
		ID:    "parent",
		Title: "Parent",
		Lineage: agent.ConversationLineage{
			Generations:      []agent.ConversationGeneration{{ID: 1, BackendState: json.RawMessage(`{"session":"a"}`)}},
			NextGenerationID: 2,
		},
	}

	fork, err := Fork(parent)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if got, want := string(fork.Lineage.Generations[0].BackendState), `{"session":"a"}`; got != want {
		t.Fatalf("fork BackendState = %q, want %q", got, want)
	}

	parent.Lineage.Generations[0].BackendState[12] = 'b'
	if got, want := string(fork.Lineage.Generations[0].BackendState), `{"session":"a"}`; got != want {
		t.Fatalf("fork BackendState = %q after parent mutation, want %q (aliased)", got, want)
	}
}

func TestForkTitleTruncation(t *testing.T) {
	// Create a session with title that, when prefixed, exceeds 80 chars
	original := Session{
		ID:        "id",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
		Title:     "12345678901234567890123456789012345678901234567890", // 50 chars
		Model:     "gpt-4",
		Lineage:   agent.ConversationLineage{NextGenerationID: 1},
	}

	forked, err := Fork(original)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}

	// "Fork of: " is 9 chars + 50 = 59, should fit
	// Verify it doesn't exceed 80 chars
	if len(forked.Title) > 80 {
		t.Errorf("forked title exceeds 80 chars: %d chars", len(forked.Title))
	}

	// Now test with a very long original title
	veryLong := Session{
		ID:        "id",
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
		Title:     "This is an extremely long title that definitely exceeds eighty characters when combined with fork prefix",
		Model:     "gpt-4",
		Lineage:   agent.ConversationLineage{NextGenerationID: 1},
	}

	forkedLong, err := Fork(veryLong)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}

	if len(forkedLong.Title) > 80 {
		t.Errorf("forked title exceeds 80 chars: %d chars, title: %q", len(forkedLong.Title), forkedLong.Title)
	}
}

func TestForkDoesNotModifyOriginal(t *testing.T) {
	originalLineage := agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{
				ID:       1,
				Messages: []agent.Message{{Role: "user", Content: "test"}},
			},
		},
		NextGenerationID: 2,
	}

	original := Session{
		ID:        "original",
		CreatedAt: time.Now().UTC().Add(-2 * time.Hour),
		UpdatedAt: time.Now().UTC().Add(-2 * time.Hour),
		Title:     "Original Title",
		Model:     "gpt-4",
		Lineage:   originalLineage,
	}

	originalID := original.ID
	originalTitle := original.Title
	originalModel := original.Model
	originalCreatedAt := original.CreatedAt
	originalUpdateAt := original.UpdatedAt

	// Fork the session
	_, err := Fork(original)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}

	// Verify original was not modified
	if original.ID != originalID {
		t.Errorf("original ID was modified")
	}
	if original.Title != originalTitle {
		t.Errorf("original Title was modified")
	}
	if original.Model != originalModel {
		t.Errorf("original Model was modified")
	}
	if original.CreatedAt != originalCreatedAt {
		t.Errorf("original CreatedAt was modified")
	}
	if original.UpdatedAt != originalUpdateAt {
		t.Errorf("original UpdatedAt was modified")
	}
}

func TestNewSessionWithGroup(t *testing.T) {
	t.Parallel()

	sess, err := NewSession("gpt-4", agent.ConversationLineage{}, "run-abc")
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	if got, want := sess.Group, "run-abc"; got != want {
		t.Fatalf("session group = %q, want %q", got, want)
	}
}

func TestNewSessionDoesNotMintPromptCacheKey(t *testing.T) {
	t.Parallel()

	sess, err := NewSession("gpt-4", agent.ConversationLineage{})
	if err != nil {
		t.Fatalf("NewSession failed: %v", err)
	}
	if sess.PromptCacheKey != "" {
		t.Fatalf("PromptCacheKey = %q, want empty (NewSession must not mint a key)", sess.PromptCacheKey)
	}
}

func TestCacheKeyFallsBackToID(t *testing.T) {
	t.Parallel()

	sess := Session{ID: "session-id-only"}
	if got, want := sess.CacheKey(), "session-id-only"; got != want {
		t.Fatalf("CacheKey() = %q, want %q", got, want)
	}
}

func TestCacheKeyPrefersStoredValue(t *testing.T) {
	t.Parallel()

	sess := Session{ID: "session-id", PromptCacheKey: "stored-key"}
	if got, want := sess.CacheKey(), "stored-key"; got != want {
		t.Fatalf("CacheKey() = %q, want %q", got, want)
	}
}

func TestForkPropagatesStoredPromptCacheKey(t *testing.T) {
	t.Parallel()

	original := Session{ID: "parent-id", PromptCacheKey: "parent-cache-key"}
	forked, err := Fork(original)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if got, want := forked.PromptCacheKey, "parent-cache-key"; got != want {
		t.Fatalf("forked PromptCacheKey = %q, want %q (inherited from parent)", got, want)
	}
	if forked.ID == original.ID {
		t.Fatalf("forked ID should differ from original")
	}
}

func TestForkOfKeylessRecordMaterializesKeyOnFirstFork(t *testing.T) {
	t.Parallel()

	// A pre-change record has no stored PromptCacheKey.
	original := Session{ID: "legacy-id"}

	firstFork, err := Fork(original)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if got, want := firstFork.PromptCacheKey, "legacy-id"; got != want {
		t.Fatalf("first fork PromptCacheKey = %q, want %q (healed to parent ID)", got, want)
	}

	secondFork, err := Fork(firstFork)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if got, want := secondFork.PromptCacheKey, "legacy-id"; got != want {
		t.Fatalf("fork-of-fork PromptCacheKey = %q, want %q (propagated, not empty)", got, want)
	}
}

func TestSessionSkillsRoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		skills []string
	}{
		{
			name:   "empty skills slice",
			skills: []string{},
		},
		{
			name:   "nil skills slice",
			skills: nil,
		},
		{
			name:   "single skill",
			skills: []string{"skill-a"},
		},
		{
			name:   "multiple skills",
			skills: []string{"skill-a", "skill-b", "skill-c"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := Session{
				ID:        "test-id",
				CreatedAt: time.Now().UTC(),
				UpdatedAt: time.Now().UTC(),
				Title:     "Test",
				Model:     "gpt-4",
				Skills:    tt.skills,
				Lineage:   agent.ConversationLineage{NextGenerationID: 1},
			}

			// Marshal to JSON
			data, err := json.Marshal(original)
			if err != nil {
				t.Fatalf("json.Marshal failed: %v", err)
			}

			// Unmarshal back
			var unmarshaled Session
			if err := json.Unmarshal(data, &unmarshaled); err != nil {
				t.Fatalf("json.Unmarshal failed: %v", err)
			}

			// Verify Skills match (handling nil vs empty slice)
			if len(unmarshaled.Skills) != len(tt.skills) {
				t.Errorf("Skills length mismatch: got %d, want %d", len(unmarshaled.Skills), len(tt.skills))
			}
			for i, skill := range tt.skills {
				if i >= len(unmarshaled.Skills) {
					t.Errorf("Skills[%d] missing after round-trip", i)
					continue
				}
				if unmarshaled.Skills[i] != skill {
					t.Errorf("Skills[%d] = %q, want %q", i, unmarshaled.Skills[i], skill)
				}
			}
		})
	}
}

func TestForkCarriesSkills(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		skills []string
	}{
		{
			name:   "fork with no skills",
			skills: nil,
		},
		{
			name:   "fork with one skill",
			skills: []string{"skill-a"},
		},
		{
			name:   "fork with multiple skills",
			skills: []string{"skill-x", "skill-y", "skill-z"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			original := Session{
				ID:        "original-id",
				CreatedAt: time.Now().UTC().Add(-time.Hour),
				UpdatedAt: time.Now().UTC().Add(-time.Hour),
				Title:     "Original",
				Model:     "gpt-4",
				Skills:    tt.skills,
				Lineage:   agent.ConversationLineage{NextGenerationID: 1},
			}

			forked, err := Fork(original)
			if err != nil {
				t.Fatalf("Fork failed: %v", err)
			}

			// Verify Skills are carried over
			if len(forked.Skills) != len(original.Skills) {
				t.Errorf("forked Skills length = %d, want %d", len(forked.Skills), len(original.Skills))
			}
			for i, skill := range original.Skills {
				if i >= len(forked.Skills) {
					t.Errorf("forked Skills[%d] missing", i)
					continue
				}
				if forked.Skills[i] != skill {
					t.Errorf("forked Skills[%d] = %q, want %q", i, forked.Skills[i], skill)
				}
			}
		})
	}
}

func TestTitleFromPromptUTF8(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "ASCII within 80 chars",
			input: "Hello world test",
			want:  "Hello world test",
		},
		{
			name:  "multi-byte characters within limit",
			input: "こんにちは世界テスト",
			want:  "こんにちは世界テスト",
		},
		{
			name:  "multi-byte characters at limit",
			input: strings.Repeat("日", 80),
			want:  strings.Repeat("日", 80),
		},
		{
			name:  "multi-byte characters exceeding limit",
			input: strings.Repeat("日", 100),
			want:  strings.Repeat("日", 80),
		},
		{
			name:  "mixed ASCII and multi-byte within limit",
			input: "Hello 世界 Test",
			want:  "Hello 世界 Test",
		},
		{
			name:  "mixed ASCII and multi-byte exceeding limit",
			input: "Test " + strings.Repeat("日", 100),
			want:  "Test " + strings.Repeat("日", 75),
		},
		{
			name:  "emoji within limit",
			input: "Hello 👋 " + strings.Repeat("World ", 10),
			want:  "Hello 👋 World World World World World World World World World World",
		},
		{
			name:  "multiple spaces collapsed",
			input: "Hello    " + strings.Repeat("日", 100),
			want:  "Hello " + strings.Repeat("日", 74),
		},
		{
			name:  "whitespace normalization with multi-byte",
			input: "  First\t\t日本語\n\nSecond  ",
			want:  "First 日本語 Second",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := TitleFromPrompt(tt.input)
			if got != tt.want {
				t.Errorf("TitleFromPrompt() = %q, want %q", got, tt.want)
			}
			// Verify result is valid UTF-8
			if !utf8.ValidString(got) {
				t.Errorf("TitleFromPrompt produced invalid UTF-8")
			}
			// Verify rune count doesn't exceed 80
			if utf8.RuneCountInString(got) > 80 {
				t.Errorf("rune count %d exceeds limit 80", utf8.RuneCountInString(got))
			}
		})
	}
}

func TestDelegationGroupsJSONAndForkIsolation(t *testing.T) {
	absent, err := json.Marshal(Session{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(absent), "delegation_groups") {
		t.Fatalf("absent ledger serialized: %s", absent)
	}

	empty := Session{DelegationGroups: &agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion, Names: []string{}}}
	encoded, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"delegation_groups":{"version":1,"names":[]}`) {
		t.Fatalf("explicit empty ledger missing: %s", encoded)
	}

	original := Session{Title: "session", DelegationGroups: &agent.DelegationGroupLedger{Version: agent.DelegationGroupLedgerVersion, Names: []string{"group"}}}
	forked, err := Fork(original)
	if err != nil {
		t.Fatal(err)
	}
	if forked.DelegationGroups == original.DelegationGroups {
		t.Fatal("fork shares delegation ledger pointer")
	}
	original.DelegationGroups.Names[0] = "changed"
	if forked.DelegationGroups.Names[0] != "group" {
		t.Fatalf("fork ledger changed with original: %#v", forked.DelegationGroups)
	}
}

func TestSubAgentOutputsJSONRoundTrip(t *testing.T) {
	ledger := &agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 7,
		Records: []agent.SubAgentOutput{{
			AgentID:   "a1",
			AgentType: "code",
			Status:    agent.SubAgentOutputPending,
			Objective: "review the change",
			BatchID:   "batch-1",
			Origin:    "main",
			Output:    "done",
		}},
	}
	encoded, err := json.Marshal(Session{ID: "round-trip", Title: "session", SubAgentOutputs: ledger})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"sub_agent_outputs"`) {
		t.Fatalf("ledger missing from serialized session: %s", encoded)
	}

	var decoded Session
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal session: %v", err)
	}
	if !reflect.DeepEqual(decoded.SubAgentOutputs, ledger) {
		t.Fatalf("decoded ledger = %#v, want %#v", decoded.SubAgentOutputs, ledger)
	}
}

func TestSubAgentOutputsLegacyJSONStaysAbsent(t *testing.T) {
	// A session file saved before the sub-agent output ledger existed.
	const legacyJSON = `{"id":"legacy-golden-session","created_at":"2026-01-02T03:04:05Z","updated_at":"2026-01-02T04:04:05Z","title":"Legacy session","model":"claude-3-5-sonnet-20241022","model_ref":"claude/sonnet","model_provider":"anthropic","mode":"build","skills":["review"],"lineage":{"generations":[{"id":1,"summary_prefix":null,"messages":[{"role":"user","content":"old question"},{"role":"summary","content":"old summary"},{"role":"assistant","content":"old answer"}]}],"next_generation_id":2}}`
	var legacy Session
	if err := json.Unmarshal([]byte(legacyJSON), &legacy); err != nil {
		t.Fatalf("unmarshal legacy session: %v", err)
	}
	if legacy.SubAgentOutputs != nil {
		t.Fatalf("legacy session decoded ledger = %#v, want nil", legacy.SubAgentOutputs)
	}

	resaved, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy session: %v", err)
	}
	if strings.Contains(string(resaved), "sub_agent_outputs") {
		t.Fatalf("re-saved legacy session gained a ledger key: %s", resaved)
	}
}

func TestSubAgentOutputsForkIsolation(t *testing.T) {
	original := Session{
		ID:    "parent",
		Title: "session",
		SubAgentOutputs: &agent.SubAgentOutputLedger{
			Version:      agent.SubAgentOutputLedgerVersion,
			LastAgentSeq: 7,
			Records:      []agent.SubAgentOutput{{AgentID: "a1", Output: "first"}},
		},
	}
	forked, err := Fork(original)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if forked.SubAgentOutputs == original.SubAgentOutputs {
		t.Fatal("fork shares sub-agent output ledger pointer")
	}
	if forked.SubAgentOutputs.LastAgentSeq != 7 {
		t.Fatalf("fork LastAgentSeq = %d, want 7", forked.SubAgentOutputs.LastAgentSeq)
	}
	if !reflect.DeepEqual(forked.SubAgentOutputs.Records, original.SubAgentOutputs.Records) {
		t.Fatalf("fork records = %#v, want %#v", forked.SubAgentOutputs.Records, original.SubAgentOutputs.Records)
	}

	original.SubAgentOutputs.LastAgentSeq = 9
	original.SubAgentOutputs.Records[0].Output = "changed"
	original.SubAgentOutputs.Records = append(original.SubAgentOutputs.Records, agent.SubAgentOutput{AgentID: "a2"})
	if forked.SubAgentOutputs.LastAgentSeq != 7 {
		t.Fatalf("fork LastAgentSeq changed with original: %d", forked.SubAgentOutputs.LastAgentSeq)
	}
	if len(forked.SubAgentOutputs.Records) != 1 || forked.SubAgentOutputs.Records[0].Output != "first" {
		t.Fatalf("fork records changed with original: %#v", forked.SubAgentOutputs.Records)
	}

	nilFork, err := Fork(Session{ID: "no-ledger"})
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if nilFork.SubAgentOutputs != nil {
		t.Fatalf("fork of session without ledger gained %#v", nilFork.SubAgentOutputs)
	}
}

func TestPersistedSubAgentOutputs(t *testing.T) {
	tests := []struct {
		name   string
		ledger *agent.SubAgentOutputLedger
	}{
		{name: "nil ledger", ledger: nil},
		{name: "zero ledger", ledger: &agent.SubAgentOutputLedger{}},
		{name: "floor only", ledger: &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 5}},
		{name: "empty records", ledger: &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, Records: []agent.SubAgentOutput{}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := PersistedSubAgentOutputs(tt.ledger); got != nil {
				t.Fatalf("PersistedSubAgentOutputs(%#v) = %#v, want nil", tt.ledger, got)
			}
		})
	}

	source := &agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 7,
		Records:      []agent.SubAgentOutput{{AgentID: "a1", Output: "first"}},
	}
	got := PersistedSubAgentOutputs(source)
	if got == nil || got == source {
		t.Fatalf("PersistedSubAgentOutputs returned %#v, want an independent copy", got)
	}
	source.LastAgentSeq = 9
	source.Records[0].Output = "changed"
	if got.Version != agent.SubAgentOutputLedgerVersion || got.LastAgentSeq != 7 {
		t.Fatalf("persisted ledger header = %#v, want version 1 and LastAgentSeq 7", got)
	}
	if len(got.Records) != 1 || got.Records[0].Output != "first" {
		t.Fatalf("persisted ledger records changed with source: %#v", got.Records)
	}
}

func TestForkPreservesMode(t *testing.T) {
	for _, mode := range []string{"", "plan", "build"} {
		t.Run("mode="+mode, func(t *testing.T) {
			forked, err := Fork(Session{ID: "orig", Title: "t", Mode: mode})
			if err != nil {
				t.Fatalf("Fork failed: %v", err)
			}
			if forked.Mode != mode {
				t.Errorf("forked Mode = %q, want %q", forked.Mode, mode)
			}
		})
	}
}

func TestForkKeepsLatestGenerationOnly(t *testing.T) {
	t.Parallel()

	gen := func(id int) agent.ConversationGeneration {
		return agent.ConversationGeneration{
			ID: id,
			SummaryPrefix: []agent.Message{
				{Role: "system", Content: fmt.Sprintf("summary %d", id)},
				{Role: "system", Content: fmt.Sprintf("summary %d tail", id)},
			},
			Messages: []agent.Message{
				{Role: "user", Content: fmt.Sprintf("message %d", id)},
				{Role: "assistant", Content: fmt.Sprintf("reply %d", id)},
			},
		}
	}

	tests := []struct {
		name        string
		generations []agent.ConversationGeneration
		wantIDs     []int
		nextID      int
	}{
		{
			name:   "zero generations",
			nextID: 1,
		},
		{
			name:        "single generation",
			generations: []agent.ConversationGeneration{gen(1)},
			wantIDs:     []int{1},
			nextID:      2,
		},
		{
			name:        "three generations keep latest",
			generations: []agent.ConversationGeneration{gen(1), gen(2), gen(3)},
			wantIDs:     []int{3},
			nextID:      4,
		},
		{
			name:        "next ID stays ahead of latest",
			generations: []agent.ConversationGeneration{gen(1), gen(2)},
			wantIDs:     []int{2},
			nextID:      9,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			forked, err := Fork(Session{
				ID:      "parent",
				Lineage: agent.ConversationLineage{Generations: tt.generations, NextGenerationID: tt.nextID},
			})
			if err != nil {
				t.Fatalf("Fork failed: %v", err)
			}

			if got, want := len(forked.Lineage.Generations), len(tt.wantIDs); got != want {
				t.Fatalf("forked generations = %d, want %d", got, want)
			}
			for i, id := range tt.wantIDs {
				kept := forked.Lineage.Generations[i]
				want := gen(id)
				if kept.ID != id {
					t.Errorf("forked generation %d ID = %d, want %d", i, kept.ID, id)
				}
				if !reflect.DeepEqual(kept.SummaryPrefix, want.SummaryPrefix) {
					t.Errorf("forked generation %d SummaryPrefix = %#v, want %#v", i, kept.SummaryPrefix, want.SummaryPrefix)
				}
				if !reflect.DeepEqual(kept.Messages, want.Messages) {
					t.Errorf("forked generation %d Messages = %#v, want %#v", i, kept.Messages, want.Messages)
				}
			}

			if got, want := forked.Lineage.NextGenerationID, tt.nextID; got != want {
				t.Errorf("forked NextGenerationID = %d, want %d", got, want)
			}
		})
	}
}

func TestForkLatestGenerationIsDeepCopied(t *testing.T) {
	t.Parallel()

	latestGen := func() agent.ConversationGeneration {
		return agent.ConversationGeneration{
			ID: 2,
			SummaryPrefix: []agent.Message{
				{Role: "system", Content: "summary"},
				{Role: "system", Content: "summary tail"},
			},
			Messages: []agent.Message{
				{Role: "user", Content: "latest"},
				{Role: "assistant", Content: "reply"},
			},
			BackendState: json.RawMessage(`{"session":"a"}`),
		}
	}

	parent := Session{
		ID: "parent",
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{
				{ID: 1, Messages: []agent.Message{{Role: "user", Content: "old"}}},
				latestGen(),
			},
			NextGenerationID: 3,
		},
	}

	fork, err := Fork(parent)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if len(fork.Lineage.Generations) != 1 {
		t.Fatalf("forked generations = %d, want 1", len(fork.Lineage.Generations))
	}

	for i := range parent.Lineage.Generations[1].SummaryPrefix {
		parent.Lineage.Generations[1].SummaryPrefix[i].Content = "MUTATED"
	}
	for i := range parent.Lineage.Generations[1].Messages {
		parent.Lineage.Generations[1].Messages[i].Content = "MUTATED"
	}
	parent.Lineage.Generations[1].BackendState[12] = 'b'

	kept := fork.Lineage.Generations[0]
	expected := latestGen()
	if !reflect.DeepEqual(kept.SummaryPrefix, expected.SummaryPrefix) {
		t.Errorf("fork SummaryPrefix = %#v after parent mutation, want %#v", kept.SummaryPrefix, expected.SummaryPrefix)
	}
	if !reflect.DeepEqual(kept.Messages, expected.Messages) {
		t.Errorf("fork Messages = %#v after parent mutation, want %#v", kept.Messages, expected.Messages)
	}
	if got, want := string(kept.BackendState), `{"session":"a"}`; got != want {
		t.Errorf("fork BackendState = %q after parent mutation, want %q", got, want)
	}
}

func TestForkKeepsParentHistoryNoteUnchanged(t *testing.T) {
	t.Parallel()

	// Note line compaction appends when the parent's history was archived.
	const note = "[steiner:history] Conversation before this summary is archived at " +
		"/home/user/.config/steiner/sessions/parent/history.md (markdown, oldest first, tool results omitted). " +
		"If a detail you need is missing from this summary, grep that file and read the matching lines."
	summary := "Earlier work summarized.\n\n" + note

	parent := Session{
		ID: "parent",
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{
				{ID: 1, Messages: []agent.Message{{Role: "user", Content: "old"}}},
				{
					ID:            2,
					SummaryPrefix: []agent.Message{{Role: "system", Content: summary}},
					Messages:      []agent.Message{{Role: "user", Content: "latest"}},
				},
			},
			NextGenerationID: 3,
		},
	}

	forked, err := Fork(parent)
	if err != nil {
		t.Fatalf("Fork failed: %v", err)
	}
	if len(forked.Lineage.Generations) != 1 {
		t.Fatalf("forked generations = %d, want 1", len(forked.Lineage.Generations))
	}

	want := []agent.Message{{Role: "system", Content: summary}}
	if got := forked.Lineage.Generations[0].SummaryPrefix; !reflect.DeepEqual(got, want) {
		t.Errorf("forked SummaryPrefix = %#v, want %#v (parent history note must survive unchanged)", got, want)
	}
}
