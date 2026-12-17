package agent

import (
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/prompt"
)

// TestFinishAssistantOnlyTurnStripsSummaryPrefixImages pins the parent behavior:
// the assistant-only turn strips image payloads from Conversation as a whole,
// including the summary prefix that Conversation already carries.
func TestFinishAssistantOnlyTurnStripsSummaryPrefixImages(t *testing.T) {
	p := newTurnProgressor(RunRequest{}, prompt.AssemblyOptions{}, nil)
	prefix := Message{
		Role:    MessageRoleSummary,
		Content: "summary",
		Images: []ImageBlock{{
			MediaType: "image/png",
			Data:      "abc123",
			Width:     100,
			Height:    200,
			SizeBytes: 2048,
		}},
	}
	lineage := ConversationLineage{
		Generations: []ConversationGeneration{
			newConversationGeneration(2, []Message{prefix}, []Message{{Role: MessageRoleUser, Content: "hello"}}),
		},
		NextGenerationID: 3,
	}
	state := RunState{Lineage: lineage, Conversation: lineage.FullMessages()}

	outcome := p.finishAssistantOnlyTurn(state)
	if !outcome.Stop || outcome.State.StopReason != StopReasonComplete {
		t.Fatalf("outcome = %+v, want stop with complete reason", outcome)
	}
	conversation := outcome.State.Conversation
	if len(conversation) != 2 {
		t.Fatalf("Conversation len = %d, want 2", len(conversation))
	}
	if len(conversation[0].Images) != 0 {
		t.Fatalf("summary prefix images = %+v, want stripped", conversation[0].Images)
	}
	if !strings.Contains(conversation[0].Content, "[image: 100x200 png 2KB]") {
		t.Fatalf("summary prefix content = %q, want the image placeholder token", conversation[0].Content)
	}
}

// TestFinishAssistantOnlyTurnEmptyLineageSeedsGeneration pins the parent
// empty-lineage shape: WithCurrentMessages on an empty lineage creates one
// generation instead of leaving the lineage empty.
func TestFinishAssistantOnlyTurnEmptyLineageSeedsGeneration(t *testing.T) {
	p := newTurnProgressor(RunRequest{}, prompt.AssemblyOptions{}, nil)
	state := RunState{Conversation: []Message{{
		Role:    MessageRoleUser,
		Content: "hi",
		Images: []ImageBlock{{
			MediaType: "image/png",
			Data:      "abc123",
			Width:     100,
			Height:    200,
			SizeBytes: 2048,
		}},
	}}}

	outcome := p.finishAssistantOnlyTurn(state)
	got := outcome.State
	if got.Lineage.Empty() {
		t.Fatal("Lineage.Empty() = true, want a seeded generation")
	}
	if len(got.Lineage.Generations) != 1 {
		t.Fatalf("generations = %d, want 1", len(got.Lineage.Generations))
	}
	if got.Lineage.NextGenerationID != 2 {
		t.Fatalf("NextGenerationID = %d, want 2", got.Lineage.NextGenerationID)
	}
	if got, want := len(got.Lineage.Generations[0].Messages), 0; got != want {
		t.Fatalf("seeded generation messages = %d, want %d (empty lineage has no stripped messages)", got, want)
	}
	if len(got.Conversation) != 1 || len(got.Conversation[0].Images) != 0 {
		t.Fatalf("Conversation = %+v, want the input message with images stripped", got.Conversation)
	}
}
