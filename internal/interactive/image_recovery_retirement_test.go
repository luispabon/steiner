package interactive

import (
	"context"
	"slices"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
)

// seedingImageRecoveryRunner mirrors the agent runner: a run keeps the image
// recovery records its seed lineage carried. A retirement that only edited the
// session's copy would therefore be undone when the run's result is adopted.
type seedingImageRecoveryRunner struct {
	enter func()
	// seeded receives the lineage each run starts from.
	seeded chan agent.ConversationLineage
}

func (r *seedingImageRecoveryRunner) Run(ctx context.Context, in RunInput) (RunResult, error) {
	if r.enter != nil {
		r.enter()
	}
	if r.seeded != nil {
		r.seeded <- in.Lineage
	}
	if err := ctx.Err(); err != nil {
		return RunResult{}, err
	}
	lineage := lineageFromMessages(in.Conversation)
	lineage.ImageRecoveries = in.Lineage.ImageRecoveries
	return RunResult{Conversation: in.Conversation, Lineage: lineage}, nil
}

func (r *seedingImageRecoveryRunner) CompactWithLineage(_ context.Context, conversation []agent.Message, _ agent.ConversationLineage, _ agent.LastMainRequest, _ []provider.ToolSpec, _ string) ([]agent.Message, bool, bool, error) {
	return conversation, false, true, nil
}

func imageRecoveryIDs(records []agent.ImageRecoveryRecord) []string {
	ids := make([]string, 0, len(records))
	for _, record := range records {
		ids = append(ids, record.ID)
	}
	return ids
}

func sessionImageRecoveryIDs(t *testing.T, s *Session) []string {
	t.Helper()
	s.mu.RLock()
	defer s.mu.RUnlock()
	return imageRecoveryIDs(s.lineage.ImageRecoveries)
}

func storedImageRecoveryIDs(t *testing.T, store sessionStore, id string) []string {
	t.Helper()
	stored, err := store.Load(id)
	if err != nil {
		t.Fatalf("load session %s: %v", id, err)
	}
	return imageRecoveryIDs(stored.Lineage.ImageRecoveries)
}

func assertRetiredImageRecoveryLanded(t *testing.T, s *Session, store sessionStore) {
	t.Helper()
	if got, want := sessionImageRecoveryIDs(t, s), []string{"record-2"}; !slices.Equal(got, want) {
		t.Fatalf("session image recoveries = %q, want %q", got, want)
	}
	if got, want := storedImageRecoveryIDs(t, store, s.SessionID()), []string{"record-2"}; !slices.Equal(got, want) {
		t.Fatalf("stored image recoveries = %q, want %q", got, want)
	}
}

func TestSubmitPromptRetiresResubmittedImageRecovery(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: &seedingImageRecoveryRunner{}})
	seedConversation(s, nil, agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()})

	if err := s.Handle(context.Background(), SubmitPrompt{
		Text:                    "resend",
		Images:                  []agent.ImageBlock{{ID: "img-1"}},
		RetiredImageRecoveryIDs: []string{"record-1"},
	}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	waitSettled(t, s)

	assertRetiredImageRecoveryLanded(t, s, store)

	// A resumed session no longer offers the retired record.
	var events []output.Event
	resumed := testNewSession(t, Dependencies{SessionStore: store, BaseEvents: output.SinkFunc(func(event output.Event) {
		events = append(events, event)
	})})
	if err := resumed.Handle(context.Background(), LoadSession{SessionID: s.SessionID()}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	payload := findImageDeliveryEvent(t, events)
	for _, record := range payload.Records {
		if record.ID == "record-1" {
			t.Fatalf("resumed recovery records = %+v, want the retired record gone", payload.Records)
		}
	}
	if !slices.ContainsFunc(payload.Records, func(record output.ImageDeliveryRecord) bool { return record.ID == "record-2" }) {
		t.Fatalf("resumed recovery records = %+v, want record-2 still offered", payload.Records)
	}
}

func TestSubmitPromptRetiresImageRecoveryBeforeTheRunFinishes(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	started := make(chan struct{})
	release := make(chan struct{})
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: &seedingImageRecoveryRunner{enter: func() {
		close(started)
		<-release
	}}})
	seedConversation(s, nil, agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()})

	if err := s.Handle(context.Background(), SubmitPrompt{
		Text:                    "resend",
		Images:                  []agent.ImageBlock{{ID: "img-1"}},
		RetiredImageRecoveryIDs: []string{"record-1"},
	}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	recv(t, started, "run start")
	// The driver checkpoints the delivery before the provider call, so the
	// retirement is already durable while the new attempt is still running.
	assertRetiredImageRecoveryLanded(t, s, store)

	close(release)
	waitSettled(t, s)
	assertRetiredImageRecoveryLanded(t, s, store)
}

func TestNormalSubmitPromptKeepsImageRecoveries(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: &seedingImageRecoveryRunner{}})
	seedConversation(s, nil, agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()})

	if err := s.Handle(context.Background(), SubmitPrompt{Text: "plain prompt"}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	waitSettled(t, s)

	want := []string{"record-1", "record-2"}
	if got := sessionImageRecoveryIDs(t, s); !slices.Equal(got, want) {
		t.Fatalf("session image recoveries = %q, want %q", got, want)
	}
	if got := storedImageRecoveryIDs(t, store, s.SessionID()); !slices.Equal(got, want) {
		t.Fatalf("stored image recoveries = %q, want %q", got, want)
	}
}

func TestDroppedSubmitPromptKeepsImageRecoveries(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: &seedingImageRecoveryRunner{}})
	seedConversation(s, nil, agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()})

	s.mu.Lock()
	s.submitSelectionHook = func() {
		// Replace the driver in the window between selection and admission, so
		// the prompt is never accepted by the driver that was selected.
		seedConversation(s, nil, agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()})
	}
	s.mu.Unlock()

	if err := s.Handle(context.Background(), SubmitPrompt{
		Text:                    "resend",
		Images:                  []agent.ImageBlock{{ID: "img-1"}},
		RetiredImageRecoveryIDs: []string{"record-1"},
	}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	waitSettled(t, s)

	want := []string{"record-1", "record-2"}
	if got := sessionImageRecoveryIDs(t, s); !slices.Equal(got, want) {
		t.Fatalf("session image recoveries = %q, want the dropped prompt to keep them", got)
	}
}

// TestNotifySteerKeepsImageRecoveryAfterTakeBack covers the lossless steer
// rule: a queued steer can be taken back before delivery, so steering never
// retires a restored recovery record. The persisted record must survive a
// taken-back steer and its discarded draft, and still resolve after resume.
func TestNotifySteerKeepsImageRecoveryAfterTakeBack(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	started := make(chan struct{})
	release := make(chan struct{})
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: &seedingImageRecoveryRunner{enter: func() {
		close(started)
		<-release
	}}})
	seedConversation(s, nil, agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()})

	if err := s.Handle(context.Background(), SubmitPrompt{Text: "start"}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	recv(t, started, "run start")

	queue := s.ActiveRunController().SteerQueue()
	queue.Add(agent.SteerMessage{Text: "resend", Images: []agent.ImageBlock{{ID: "img-1"}}})
	if err := s.Handle(context.Background(), NotifySteer{}); err != nil {
		t.Fatalf("NotifySteer: %v", err)
	}
	// ctrl+g takes the queued steer back, so it is never delivered.
	if got := queue.Drain(); len(got) != 1 {
		t.Fatalf("taken back steers = %+v, want the queued steer", got)
	}

	want := []string{"record-1", "record-2"}
	assertKept := func(when string) {
		t.Helper()
		if got := sessionImageRecoveryIDs(t, s); !slices.Equal(got, want) {
			t.Fatalf("%s: session image recoveries = %q, want %q", when, got, want)
		}
		if got := storedImageRecoveryIDs(t, store, s.SessionID()); !slices.Equal(got, want) {
			t.Fatalf("%s: stored image recoveries = %q, want %q", when, got, want)
		}
	}
	assertKept("after take-back")

	close(release)
	waitSettled(t, s)
	assertKept("after the run settled")

	// A resumed session still offers the record, so /image-retry resolves it.
	var events []output.Event
	resumed := testNewSession(t, Dependencies{SessionStore: store, BaseEvents: output.SinkFunc(func(event output.Event) {
		events = append(events, event)
	})})
	if err := resumed.Handle(context.Background(), LoadSession{SessionID: s.SessionID()}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	payload := findImageDeliveryEvent(t, events)
	if !slices.ContainsFunc(payload.Records, func(record output.ImageDeliveryRecord) bool { return record.ID == "record-1" }) {
		t.Fatalf("resumed recovery records = %+v, want record-1 still offered", payload.Records)
	}
}

func TestLoadSessionAfterRetirementOffersNoRetiredRecord(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	store.loadedSessions["saved"] = session.Session{
		ID:      "saved",
		Lineage: agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()},
	}
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: &seedingImageRecoveryRunner{}})
	if err := s.Handle(context.Background(), LoadSession{SessionID: "saved"}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}

	if err := s.Handle(context.Background(), SubmitPrompt{
		Text:                    "resend",
		Images:                  []agent.ImageBlock{{ID: "img-1"}},
		RetiredImageRecoveryIDs: []string{"record-1"},
	}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	waitSettled(t, s)

	want := []string{"record-2"}
	if got := sessionImageRecoveryIDs(t, s); !slices.Equal(got, want) {
		t.Fatalf("session image recoveries = %q, want %q", got, want)
	}
	if got := storedImageRecoveryIDs(t, store, "saved"); !slices.Equal(got, want) {
		t.Fatalf("stored image recoveries = %q, want %q", got, want)
	}
}

// TestRunSeedOmitsRetiredImageRecovery pins the driver run seed filter: a run
// that started from a lineage still carrying a retired record would hand it
// back through its result and could report it again. Removing the filter makes
// the seed contain record-1 and fails this test.
func TestRunSeedOmitsRetiredImageRecovery(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	seeded := make(chan agent.ConversationLineage, 1)
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: &seedingImageRecoveryRunner{seeded: seeded}})
	seedConversation(s, nil, agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()})

	if err := s.Handle(context.Background(), SubmitPrompt{
		Text:                    "resend",
		Images:                  []agent.ImageBlock{{ID: "img-1"}},
		RetiredImageRecoveryIDs: []string{"record-1"},
	}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}

	seed := recv(t, seeded, "run seed")
	if got, want := imageRecoveryIDs(seed.ImageRecoveries), []string{"record-2"}; !slices.Equal(got, want) {
		t.Fatalf("run seed image recoveries = %q, want %q", got, want)
	}
	waitSettled(t, s)
}

// TestForkKeepsRecordRetiredByItsSourceSession covers retirement scoping: a
// fork saved before its parent retired a record still carries that record ID,
// and loading the fork in the same process must not strip it on the fork's
// next save. The parent's own retirement stays in force.
func TestForkKeepsRecordRetiredByItsSourceSession(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	store.loadedSessions["parent"] = session.Session{
		ID:      "parent",
		Title:   "parent",
		Lineage: agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()},
	}
	store.loadedSessions["fork"] = session.Session{
		ID:      "fork",
		Title:   "fork",
		Lineage: agent.ConversationLineage{ImageRecoveries: imageRecoveryFixture()},
	}
	s := testNewSession(t, Dependencies{SessionStore: store, Runner: &seedingImageRecoveryRunner{}})

	if err := s.Handle(context.Background(), LoadSession{SessionID: "parent"}); err != nil {
		t.Fatalf("LoadSession parent: %v", err)
	}
	if err := s.Handle(context.Background(), SubmitPrompt{
		Text:                    "resend",
		Images:                  []agent.ImageBlock{{ID: "img-1"}},
		RetiredImageRecoveryIDs: []string{"record-1"},
	}); err != nil {
		t.Fatalf("SubmitPrompt: %v", err)
	}
	waitSettled(t, s)
	if got, want := storedImageRecoveryIDs(t, store, "parent"), []string{"record-2"}; !slices.Equal(got, want) {
		t.Fatalf("stored parent image recoveries = %q, want %q", got, want)
	}

	if err := s.Handle(context.Background(), LoadSession{SessionID: "fork"}); err != nil {
		t.Fatalf("LoadSession fork: %v", err)
	}
	if err := s.Handle(context.Background(), SubmitPrompt{Text: "fork prompt"}); err != nil {
		t.Fatalf("SubmitPrompt in fork: %v", err)
	}
	waitSettled(t, s)

	want := []string{"record-1", "record-2"}
	if got := sessionImageRecoveryIDs(t, s); !slices.Equal(got, want) {
		t.Fatalf("session image recoveries in fork = %q, want %q", got, want)
	}
	if got := storedImageRecoveryIDs(t, store, "fork"); !slices.Equal(got, want) {
		t.Fatalf("stored fork image recoveries = %q, want %q", got, want)
	}
	if got, want := storedImageRecoveryIDs(t, store, "parent"), []string{"record-2"}; !slices.Equal(got, want) {
		t.Fatalf("stored parent image recoveries after the fork save = %q, want %q", got, want)
	}
}
