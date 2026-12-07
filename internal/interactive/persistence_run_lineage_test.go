package interactive

import (
	"errors"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/session"
)

func pendingDeliveryMessage(text string) agent.Message {
	return agent.Message{
		Role:    agent.MessageRoleUser,
		Content: text,
		ProviderMetadata: &agent.MessageProviderMetadata{PendingImageDelivery: &agent.PendingImageDelivery{
			Retained: agent.RetainedImageContext{Role: agent.MessageRoleUser, Content: text},
			Records:  []agent.ImageRecoveryRecord{{ID: "record-1", Text: text, Images: []agent.ImageReference{{ID: "img-1"}}}},
		}},
	}
}

func singleGenerationLineage(messages ...agent.Message) agent.ConversationLineage {
	return agent.ConversationLineage{
		Generations:      []agent.ConversationGeneration{{ID: 1, Messages: messages}},
		NextGenerationID: 2,
	}
}

func TestPersistRunLineageSavesPendingDelivery(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	prior := agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{ID: 1, Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "older"}}},
			{ID: 2, Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "hi"}}},
		},
		NextGenerationID: 3,
	}
	store.loadedSessions["session-1"] = session.Session{ID: "session-1", Model: "test-model", Lineage: prior}
	runLineage := singleGenerationLineage(
		agent.Message{Role: agent.MessageRoleUser, Content: "hi"},
		pendingDeliveryMessage("see attached"),
	)

	if err := PersistRunLineage(store, "session-1", runLineage); err != nil {
		t.Fatalf("PersistRunLineage() error = %v", err)
	}
	saved := store.savedSessions["session-1"]
	if saved.Model != "test-model" {
		t.Fatalf("saved model = %q, want the existing session metadata", saved.Model)
	}
	if len(saved.Lineage.Generations) != 2 {
		t.Fatalf("saved generations = %d, want the older generation kept", len(saved.Lineage.Generations))
	}
	latest := saved.Lineage.Generations[1]
	if latest.ID != 2 || len(latest.Messages) != 2 {
		t.Fatalf("saved latest generation = %+v, want the run's messages on the existing generation", latest)
	}
	if latest.Messages[1].PendingImageDelivery() == nil {
		t.Fatalf("saved delivery lost its marker: %+v", latest.Messages[1])
	}
}

// failingSaveStore returns err from Save so a caller's failure handling can be
// exercised without a real store.
type failingSaveStore struct {
	sessionStore
	err error
}

func (s failingSaveStore) Save(session.Session) error { return s.err }

func TestPersistRunLineageReturnsFailures(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	store.loadedSessions["session-1"] = session.Session{ID: "session-1", Model: "test-model"}
	runLineage := singleGenerationLineage(pendingDeliveryMessage("see attached"))

	t.Run("save", func(t *testing.T) {
		t.Parallel()
		err := PersistRunLineage(failingSaveStore{sessionStore: store, err: errors.New("disk full")}, "session-1", runLineage)
		if err == nil {
			t.Fatal("PersistRunLineage() = nil, want the save error")
		}
	})
	t.Run("load", func(t *testing.T) {
		t.Parallel()
		if err := PersistRunLineage(store, "missing", runLineage); err == nil {
			t.Fatal("PersistRunLineage() = nil, want the load error")
		}
	})
	t.Run("no store", func(t *testing.T) {
		t.Parallel()
		if err := PersistRunLineage(nil, "session-1", runLineage); err != nil {
			t.Fatalf("PersistRunLineage() error = %v, want nil without a store", err)
		}
	})
	t.Run("no lineage", func(t *testing.T) {
		t.Parallel()
		if err := PersistRunLineage(store, "session-1", agent.ConversationLineage{}); err != nil {
			t.Fatalf("PersistRunLineage() error = %v, want nil without a lineage", err)
		}
	})
}
