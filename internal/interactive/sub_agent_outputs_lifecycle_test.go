package interactive

import (
	"context"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool"
)

// testOutputScopes is an in-memory stand-in for the supervisor's delegation
// scopes: it opens and releases scopes, seeds output records, and snapshots
// them back.
type testOutputScopes struct {
	mu       sync.Mutex
	next     int
	counter  uint64
	scopes   map[string]map[string]agent.SubAgentOutput
	seeds    []testOutputSeed
	released []string
}

type testOutputSeed struct {
	scope  string
	ledger agent.SubAgentOutputLedger
}

func newTestOutputScopes() *testOutputScopes {
	return &testOutputScopes{
		scopes: make(map[string]map[string]agent.SubAgentOutput),
	}
}

func (o *testOutputScopes) open(agent.DelegationGroupLedger) (string, func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.next++
	id := "outputs-" + strconv.Itoa(o.next)
	o.scopes[id] = make(map[string]agent.SubAgentOutput)
	return id, func() { o.release(id) }
}

func (o *testOutputScopes) release(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if _, ok := o.scopes[id]; ok {
		o.released = append(o.released, id)
	}
	delete(o.scopes, id)
}

func (o *testOutputScopes) seed(id string, l agent.SubAgentOutputLedger) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.seeds = append(o.seeds, testOutputSeed{scope: id, ledger: l.Clone()})
	// Seeding raises the agent ID counter like Supervisor.SeedSubAgentOutputs.
	o.counter = max(o.counter, l.LastAgentSeq)
	for _, record := range l.Records {
		if seq, ok := delegation.ParseAgentSeq(record.AgentID); ok {
			o.counter = max(o.counter, seq)
		}
	}
	if _, ok := o.scopes[id]; !ok {
		return
	}
	next := make(map[string]agent.SubAgentOutput, len(l.Records))
	for _, record := range l.Records {
		next[record.AgentID] = record
	}
	o.scopes[id] = next
}

func (o *testOutputScopes) snapshot(id string) (agent.SubAgentOutputLedger, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	records, ok := o.scopes[id]
	if !ok {
		return agent.SubAgentOutputLedger{}, false
	}
	out := make([]agent.SubAgentOutput, 0, len(records))
	for _, record := range records {
		out = append(out, record)
	}
	sort.Slice(out, func(i, j int) bool {
		seqI, okI := delegation.ParseAgentSeq(out[i].AgentID)
		seqJ, okJ := delegation.ParseAgentSeq(out[j].AgentID)
		switch {
		case okI && okJ:
			return seqI < seqJ
		case okI != okJ:
			return okI
		default:
			return out[i].AgentID < out[j].AgentID
		}
	})
	return agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: o.counter, Records: out}, true
}

func (o *testOutputScopes) set(id string, records ...agent.SubAgentOutput) {
	o.mu.Lock()
	defer o.mu.Unlock()
	next := make(map[string]agent.SubAgentOutput, len(records))
	for _, record := range records {
		next[record.AgentID] = record
	}
	o.scopes[id] = next
}

func (o *testOutputScopes) releaseAll() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for id := range o.scopes {
		o.released = append(o.released, id)
	}
	clear(o.scopes)
}

func (o *testOutputScopes) seedCalls() []testOutputSeed {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]testOutputSeed(nil), o.seeds...)
}

func (o *testOutputScopes) seeded(t *testing.T, scope string) agent.SubAgentOutputLedger {
	t.Helper()
	for _, call := range o.seedCalls() {
		if call.scope == scope {
			return call.ledger
		}
	}
	t.Fatalf("scope %q was never seeded", scope)
	return agent.SubAgentOutputLedger{}
}

func outputLedger(seq uint64, records ...agent.SubAgentOutput) *agent.SubAgentOutputLedger {
	return &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: seq, Records: records}
}

func admissionMessage(agentID string) agent.Message {
	return agent.Message{Role: agent.MessageRoleTool, DelegationAdmission: &tool.DelegationAdmission{Status: tool.DelegationAdmissionAccepted, AgentID: agentID}}
}

func setSubAgentOutputs(s *Session, ledger *agent.SubAgentOutputLedger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subAgentOutputs = agent.CloneSubAgentOutputLedger(ledger)
}

// recreateDriver swaps in a driver over the current session state so a
// preceding seed of subAgentOutputs is exercised.
func recreateDriver(t *testing.T, s *Session) {
	t.Helper()
	s.mu.Lock()
	old := s.driver
	s.driver = s.newDriverLocked(s.conversation, s.lineage)
	s.mu.Unlock()
	s.retireDriver(old)
}

// eventCollector is a concurrency-safe event sink: the driver loop emits while
// the test goroutine reads.
type eventCollector struct {
	mu     sync.Mutex
	events []output.Event
}

func (c *eventCollector) Emit(event output.Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, event)
}

func (c *eventCollector) snapshot() []output.Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]output.Event(nil), c.events...)
}

// subAgentOutputsOf reads the session's output ledger under the session lock,
// because the driver writes it from its own goroutine.
func subAgentOutputsOf(s *Session) *agent.SubAgentOutputLedger {
	s.mu.Lock()
	defer s.mu.Unlock()
	return agent.CloneSubAgentOutputLedger(s.subAgentOutputs)
}

// subAgentWarningNotes collects the notes of every session-health warning event.
func subAgentWarningNotes(events []output.Event) []string {
	var notes []string
	for _, event := range events {
		var payloadNotes []string
		var severity string
		switch payload := event.Payload.(type) {
		case output.ContextSessionHealthEvent:
			payloadNotes, severity = payload.Notes, payload.Severity
		case output.ContextDiagnosticsEvent:
			payloadNotes, severity = payload.Notes, payload.Severity
		}
		if severity == "warning" {
			notes = append(notes, payloadNotes...)
		}
	}
	return notes
}

func TestNewDriverSeedsSubAgentOutputs(t *testing.T) {
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	setSubAgentOutputs(s, outputLedger(4, agent.SubAgentOutput{AgentID: "child-4", AgentType: "code", Status: "complete", Output: "found"}))
	recreateDriver(t, s)

	seed := scopes.seeded(t, s.driver.groupScope)
	if !reflect.DeepEqual(seed.Records, []agent.SubAgentOutput{{AgentID: "child-4", AgentType: "code", Status: "complete", Output: "found"}}) {
		t.Fatalf("seeded records = %+v", seed.Records)
	}
	if seed.LastAgentSeq != 4 {
		t.Fatalf("seeded sequence = %d, want 4", seed.LastAgentSeq)
	}

	snap := s.driver.drv.Snapshot().OutputLedger
	if len(snap.Records) != 1 || snap.Records[0].Output != "found" {
		t.Fatalf("driver output ledger = %+v", snap)
	}
	snap.Records[0].Output = "mutated"
	if got := s.driver.drv.Snapshot().OutputLedger.Records[0].Output; got != "found" {
		t.Fatalf("driver snapshot aliases scope records: %q", got)
	}
}

func TestSubAgentOutputsSnapshotDoesNotTakeSessionLock(t *testing.T) {
	scopes := newTestOutputScopes()
	var sessionRef *Session
	s := testNewSession(t, Dependencies{
		OpenGroupScope:      scopes.open,
		SeedSubAgentOutputs: scopes.seed,
		SnapshotSubAgentOutputs: func(scope string) (agent.SubAgentOutputLedger, bool) {
			// The session lock must be free while the driver snapshots outputs.
			_ = sessionRef.SessionID()
			return scopes.snapshot(scope)
		},
	})
	sessionRef = s
	snapshot := make(chan agent.DriverSnapshot, 1)
	go func() { snapshot <- s.currentDriver().Snapshot() }()
	select {
	case <-snapshot:
	case <-time.After(5 * time.Second):
		t.Fatal("output snapshot callback blocked on the session lock")
	}
}

func TestLoadSessionRestoresSubAgentOutputsIntoNewScope(t *testing.T) {
	store := newMockSessionStore()
	store.loadedSessions["saved"] = session.Session{
		ID:              "saved",
		Model:           "test",
		Lineage:         lineageOf(admissionMessage("child-4")),
		SubAgentOutputs: outputLedger(4, agent.SubAgentOutput{AgentID: "child-4", AgentType: "code", Status: "complete", Output: "kept"}),
	}
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		SessionStore:            store,
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	if err := s.loadSession(context.Background(), "saved"); err != nil {
		t.Fatalf("loadSession() = %v", err)
	}
	if got := subAgentOutputsOf(s); got == nil || len(got.Records) != 1 || got.Records[0].Output != "kept" {
		t.Fatalf("session outputs = %+v", got)
	}
	if got := scopes.seeded(t, s.driver.groupScope).Records; len(got) != 1 || got[0].AgentID != "child-4" {
		t.Fatalf("restored seed = %+v", got)
	}
	if err := s.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v", err)
	}
	saved := store.savedSessions["saved"]
	if saved.SubAgentOutputs == nil || len(saved.SubAgentOutputs.Records) != 1 || saved.SubAgentOutputs.Records[0].Output != "kept" {
		t.Fatalf("saved outputs = %+v", saved.SubAgentOutputs)
	}
}

func TestLoadSessionUnknownSubAgentOutputsWarnsAndRebuildsFloor(t *testing.T) {
	store := newMockSessionStore()
	store.loadedSessions["future"] = session.Session{
		ID:             "future",
		Model:          "test",
		Lineage:        lineageOf(admissionMessage("child-7")),
		SubAgentLedger: []agent.SubAgentLedgerEntry{{AgentID: "child-9"}},
		SubAgentOutputs: &agent.SubAgentOutputLedger{
			Version:      agent.SubAgentOutputLedgerVersion + 1,
			LastAgentSeq: 40,
			Records:      []agent.SubAgentOutput{{AgentID: "child-40", Status: "complete", Output: "stale"}},
		},
	}
	events := &eventCollector{}
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		BaseEvents:              events,
		SessionStore:            store,
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	if err := s.loadSession(context.Background(), "future"); err != nil {
		t.Fatalf("loadSession() = %v", err)
	}

	warned := false
	wantNote := "unsupported ledger version " + strconv.Itoa(agent.SubAgentOutputLedgerVersion+1)
	for _, event := range events.snapshot() {
		var notes []string
		var severity string
		switch payload := event.Payload.(type) {
		case output.ContextSessionHealthEvent:
			notes, severity = payload.Notes, payload.Severity
		case output.ContextDiagnosticsEvent:
			notes, severity = payload.Notes, payload.Severity
		}
		if severity != "warning" {
			continue
		}
		for _, note := range notes {
			if strings.Contains(note, wantNote) {
				warned = true
			}
		}
	}
	if !warned {
		t.Fatalf("events = %#v, want an unsupported-version session-health warning", events.snapshot())
	}

	// A driver save after the load may rewrite the ledger with an empty,
	// non-nil record slice, so compare content rather than nil-ness.
	if got := subAgentOutputsOf(s); got == nil || got.Version != agent.SubAgentOutputLedgerVersion || got.LastAgentSeq != 9 || len(got.Records) != 0 {
		t.Fatalf("session outputs = %+v, want floor 9 and no records", got)
	}
	seed := scopes.seeded(t, s.driver.groupScope)
	if seed.LastAgentSeq != 9 || len(seed.Records) != 0 {
		t.Fatalf("reseeded ledger = %+v, want floor 9 and no records", seed)
	}
	if got := s.driver.drv.Snapshot().OutputLedger.Records; len(got) != 0 {
		t.Fatalf("driver records = %+v, want none", got)
	}
}

func TestLoadSessionLegacySubAgentOutputsBackfillsFloor(t *testing.T) {
	store := newMockSessionStore()
	store.loadedSessions["legacy"] = session.Session{
		ID:      "legacy",
		Model:   "test",
		Lineage: lineageOf(admissionMessage("child-3"), agent.Message{Role: agent.MessageRoleAssistant, Content: "answer"}, admissionMessage("child-6")),
	}
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		SessionStore:            store,
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	if err := s.loadSession(context.Background(), "legacy"); err != nil {
		t.Fatalf("loadSession() = %v", err)
	}
	want := &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 6}
	if got := subAgentOutputsOf(s); !reflect.DeepEqual(got, want) {
		t.Fatalf("session outputs = %+v, want %+v", got, want)
	}
	if seed := scopes.seeded(t, s.driver.groupScope); seed.LastAgentSeq != 6 || len(seed.Records) != 0 {
		t.Fatalf("legacy seed = %+v, want floor 6 and no records", seed)
	}
}

func TestLoadSessionDropsMalformedSubAgentHistory(t *testing.T) {
	malformed := agent.SubAgentOutput{
		AgentID:   "child-7",
		AgentType: "code",
		Status:    agent.SubAgentOutputComplete,
		Objective: "keep the mirror",
		Output:    "kept",
		Runs: []agent.SubAgentRun{
			{Seq: 4, Status: agent.SubAgentOutputComplete, Output: "kept"},
			{Seq: 4, Status: agent.SubAgentOutputPending},
		},
	}
	valid := agent.SubAgentOutput{
		AgentID:   "child-3",
		AgentType: "explore",
		Status:    agent.SubAgentOutputPending,
		Runs:      []agent.SubAgentRun{{Seq: 2, Status: agent.SubAgentOutputPending}},
	}
	badMirror := agent.SubAgentOutput{
		AgentID:   "child-5",
		AgentType: "review",
		Status:    string(delegation.StatusRunning),
		Output:    "stale",
		Runs:      []agent.SubAgentRun{{Seq: 3, Status: agent.SubAgentOutputComplete, Output: "delivered"}},
	}
	store := newMockSessionStore()
	store.loadedSessions["malformed"] = session.Session{
		ID:              "malformed",
		Model:           "test",
		Lineage:         lineageOf(admissionMessage("child-3")),
		SubAgentOutputs: outputLedger(7, malformed, valid, badMirror),
	}
	events := &eventCollector{}
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		BaseEvents:              events,
		SessionStore:            store,
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	if err := s.loadSession(context.Background(), "malformed"); err != nil {
		t.Fatalf("loadSession() = %v", err)
	}

	got := subAgentOutputsOf(s)
	if got == nil || got.LastAgentSeq != 7 || len(got.Records) != 3 {
		t.Fatalf("session outputs = %+v, want three records at sequence floor 7", got)
	}
	if record := got.Records[0]; record.AgentID != "child-7" || record.Runs != nil || record.CancelledBeforeStart != 0 {
		t.Fatalf("malformed record = %+v, want its history dropped", record)
	}
	if record := got.Records[0]; record.Status != agent.SubAgentOutputComplete || record.Output != "kept" || record.Objective != "keep the mirror" {
		t.Fatalf("malformed record mirror = %+v, want it preserved", record)
	}
	if !reflect.DeepEqual(got.Records[1], valid) {
		t.Fatalf("valid record = %+v, want %+v", got.Records[1], valid)
	}
	if record := got.Records[2]; record.AgentID != "child-5" || record.Status != agent.SubAgentOutputLost || record.Output != "" {
		t.Fatalf("corrupt mirror record = %+v, want a normalized summary", record)
	}
	if record := got.Records[2]; !reflect.DeepEqual(record.Runs, badMirror.Runs) {
		t.Fatalf("corrupt mirror record runs = %+v, want the valid history kept", record.Runs)
	}
	if seed := scopes.seeded(t, s.driver.groupScope); !reflect.DeepEqual(seed, *got) {
		t.Fatalf("seeded ledger = %+v, want %+v", seed, *got)
	}
	if savedRecord := store.loadedSessions["malformed"].SubAgentOutputs.Records[0]; len(savedRecord.Runs) != 2 {
		t.Fatalf("loaded session ledger was mutated: %+v", savedRecord)
	}

	var dropped []string
	for _, note := range subAgentWarningNotes(events.snapshot()) {
		if strings.Contains(note, "child-7") {
			dropped = append(dropped, note)
		}
	}
	if len(dropped) != 1 {
		t.Fatalf("session-health warnings = %v, want one naming child-7", subAgentWarningNotes(events.snapshot()))
	}
	var repaired []string
	for _, note := range subAgentWarningNotes(events.snapshot()) {
		if strings.Contains(note, "child-5") {
			repaired = append(repaired, note)
		}
	}
	if len(repaired) != 1 || !strings.Contains(repaired[0], "corrupt summary") {
		t.Fatalf("session-health warnings = %v, want one summary warning for child-5", subAgentWarningNotes(events.snapshot()))
	}
	for _, note := range subAgentWarningNotes(events.snapshot()) {
		if strings.Contains(note, "child-3") {
			t.Fatalf("valid record was warned about: %q", note)
		}
	}
}

func TestLoadSessionNormalizesPendingOutputsToLost(t *testing.T) {
	store := newMockSessionStore()
	store.loadedSessions["saved-pending"] = session.Session{
		ID:             "saved-pending",
		Model:          "test",
		Lineage:        lineageOf(userMsg("hi")),
		SubAgentLedger: []agent.SubAgentLedgerEntry{{AgentID: "child-11", AgentType: "code"}},
		SubAgentOutputs: outputLedger(11, agent.SubAgentOutput{
			AgentID:   "child-11",
			AgentType: "code",
			Status:    agent.SubAgentOutputPending,
			Objective: "pending work",
			BatchID:   "batch-1",
			Origin:    "dead-process",
		}),
	}
	supervisor := delegation.NewSupervisor(delegation.SupervisorOptions{})
	var scope string
	s := testNewSession(t, Dependencies{
		SessionStore: store,
		OpenGroupScope: func(seed agent.DelegationGroupLedger) (string, func()) {
			var release func()
			scope, release = supervisor.OpenGroupScope(seed)
			return scope, release
		},
		SeedSubAgentOutputs:     supervisor.SeedSubAgentOutputs,
		SnapshotSubAgentOutputs: supervisor.SnapshotSubAgentOutputs,
	})
	if err := s.loadSession(context.Background(), "saved-pending"); err != nil {
		t.Fatalf("loadSession() = %v", err)
	}
	ledger, ok := supervisor.SnapshotSubAgentOutputs(scope)
	if !ok {
		t.Fatal("loaded scope is gone")
	}
	if len(ledger.Records) != 1 {
		t.Fatalf("loaded records = %+v", ledger.Records)
	}
	record := ledger.Records[0]
	wantStatus := agent.LostSubAgentCompletion(agent.SubAgentLedgerEntry{AgentID: "child-11"}).Status
	if record.Status != wantStatus || record.Output != "" {
		t.Fatalf("loaded pending record = %+v, want status %q and no output", record, wantStatus)
	}
	if record.AgentType != "code" || record.Objective != "pending work" || record.BatchID != "batch-1" || record.Origin != "dead-process" {
		t.Fatalf("loaded record metadata = %+v", record)
	}
}

func TestSaveSessionOmitsSubAgentOutputsWithoutRecords(t *testing.T) {
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store})
	setSubAgentOutputs(s, &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 5})
	if err := s.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v", err)
	}
	if got := store.savedSessions[s.SessionID()].SubAgentOutputs; got != nil {
		t.Fatalf("saved outputs = %+v, want none", got)
	}

	setSubAgentOutputs(s, outputLedger(6, agent.SubAgentOutput{AgentID: "child-6", Status: "complete", Output: "kept"}))
	if err := s.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v", err)
	}
	saved := store.savedSessions[s.SessionID()]
	if saved.SubAgentOutputs == nil || len(saved.SubAgentOutputs.Records) != 1 {
		t.Fatalf("saved outputs = %+v", saved.SubAgentOutputs)
	}
	saved.SubAgentOutputs.Records[0].Output = "changed"
	if got := s.subAgentOutputs.Records[0].Output; got != "kept" {
		t.Fatalf("saved outputs alias the session ledger: %q", got)
	}
}

func TestSnapshotUnchangedIgnoresSubAgentOutputCounter(t *testing.T) {
	records := []agent.SubAgentOutput{{AgentID: "child-1", Status: "complete", Output: "x"}}
	previous := &agent.DriverSnapshot{OutputLedger: agent.SubAgentOutputLedger{Version: 1, LastAgentSeq: 1, Records: records}}
	sameRecords := agent.DriverSnapshot{OutputLedger: agent.SubAgentOutputLedger{Version: 1, LastAgentSeq: 9000, Records: records}}
	if !snapshotUnchanged(previous, sameRecords) {
		t.Fatal("a moved sequence counter rewrote an untouched session")
	}
	changedRecords := agent.DriverSnapshot{OutputLedger: agent.SubAgentOutputLedger{Version: 1, LastAgentSeq: 1, Records: []agent.SubAgentOutput{{AgentID: "child-1", Status: "complete", Output: "y"}}}}
	if snapshotUnchanged(previous, changedRecords) {
		t.Fatal("a changed record was treated as unchanged")
	}
	if snapshotUnchanged(&agent.DriverSnapshot{}, changedRecords) {
		t.Fatal("a first record on an empty conversation was treated as unchanged")
	}
}

func TestCompactionKeepsSubAgentOutputs(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store, Config: guardTestConfig()})
	setSubAgentOutputs(s, outputLedger(6, agent.SubAgentOutput{AgentID: "child-6", Status: "complete", Output: "kept"}))
	s.SetRunner(&runExecutorFunc{
		run: func(_ context.Context, conv []agent.Message) (RunResult, error) {
			return RunResult{Conversation: conv}, nil
		},
		compact: func(context.Context, []agent.Message, []provider.ToolSpec) ([]agent.Message, error) {
			return []agent.Message{{Role: agent.MessageRoleSummary, Content: "compacted"}}, nil
		},
	})
	original := twoTurnConversation()
	seedConversation(s, original, lineageOf(original...))
	compactAndWait(t, s, "")

	saved := store.savedSessions[s.SessionID()]
	if saved.SubAgentOutputs == nil || len(saved.SubAgentOutputs.Records) != 1 || saved.SubAgentOutputs.Records[0].Output != "kept" {
		t.Fatalf("post-compaction outputs = %+v", saved.SubAgentOutputs)
	}
}

func TestForkSessionCopiesSubAgentOutputs(t *testing.T) {
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store})
	parentID := s.SessionID()
	setSubAgentOutputs(s, outputLedger(4, agent.SubAgentOutput{AgentID: "child-4", Status: "complete", Output: "kept"}))
	if err := s.handleForkSession(context.Background()); err != nil {
		t.Fatalf("handleForkSession() = %v", err)
	}
	forkID := s.SessionID()
	if forkID == parentID {
		t.Fatal("fork kept the parent session ID")
	}
	forked := store.savedSessions[forkID]
	if forked.SubAgentOutputs == nil || len(forked.SubAgentOutputs.Records) != 1 || forked.SubAgentOutputs.Records[0].Output != "kept" {
		t.Fatalf("fork outputs = %+v", forked.SubAgentOutputs)
	}
	forked.SubAgentOutputs.Records[0].Output = "changed"
	if got := s.subAgentOutputs.Records[0].Output; got != "kept" {
		t.Fatalf("fork outputs alias the live session: %q", got)
	}
}

func TestForkSavedSessionCopiesSubAgentOutputs(t *testing.T) {
	store := newMockSessionStore()
	store.loadedSessions["parent"] = session.Session{
		ID:              "parent",
		Title:           "Parent",
		Model:           "test",
		Lineage:         lineageOf(userMsg("hi"), agent.Message{Role: agent.MessageRoleAssistant, Content: "hello"}),
		SubAgentOutputs: outputLedger(4, agent.SubAgentOutput{AgentID: "child-4", Status: "complete", Output: "kept"}),
	}
	s := testNewSession(t, Dependencies{SessionStore: store})
	if err := s.handleForkSavedSession(context.Background(), "parent"); err != nil {
		t.Fatalf("handleForkSavedSession() = %v", err)
	}
	forkID := s.SessionID()
	if forkID == "parent" {
		t.Fatal("fork kept the parent session ID")
	}
	if got := store.savedSessions[forkID].SubAgentOutputs; got == nil || len(got.Records) != 1 || got.Records[0].Output != "kept" {
		t.Fatalf("fork outputs = %+v", got)
	}
	if got := s.subAgentOutputs; got == nil || len(got.Records) != 1 || got.Records[0].Output != "kept" {
		t.Fatalf("loaded fork outputs = %+v", got)
	}
}

func TestClearConversationDropsSubAgentOutputs(t *testing.T) {
	store := newMockSessionStore()
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		SessionStore:            store,
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	setSubAgentOutputs(s, outputLedger(4, agent.SubAgentOutput{AgentID: "child-4", Status: "complete", Output: "kept"}))
	if err := s.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v", err)
	}
	oldID := s.SessionID()
	if err := s.clearConversation(); err != nil {
		t.Fatalf("clearConversation() = %v", err)
	}
	waitSettled(t, s)
	if s.SessionID() == oldID {
		t.Fatal("clear kept the session ID")
	}
	if s.subAgentOutputs != nil {
		t.Fatalf("session outputs after clear = %+v, want none", s.subAgentOutputs)
	}
	if got := s.driver.drv.Snapshot().OutputLedger.Records; len(got) != 0 {
		t.Fatalf("driver records after clear = %+v, want none", got)
	}
	if err := s.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v", err)
	}
	if got := store.savedSessions[s.SessionID()].SubAgentOutputs; got != nil {
		t.Fatalf("cleared session outputs = %+v, want none", got)
	}
	if got := store.savedSessions[oldID].SubAgentOutputs; got == nil || len(got.Records) != 1 {
		t.Fatalf("previous session outputs = %+v, want the saved records", got)
	}
}

func TestRotateKeepsSubAgentOutputs(t *testing.T) {
	store := newMockSessionStore()
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		SessionStore:            store,
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	setSubAgentOutputs(s, outputLedger(4, agent.SubAgentOutput{AgentID: "child-4", Status: "complete", Output: "kept"}))
	scopes.set(s.driver.groupScope, agent.SubAgentOutput{AgentID: "child-4", Status: "complete", Output: "kept"})
	oldID := s.SessionID()
	if err := s.Handle(context.Background(), RotateSession{}); err != nil {
		t.Fatalf("RotateSession error = %v", err)
	}
	waitSettled(t, s)
	if s.SessionID() == oldID {
		t.Fatal("rotate kept the session ID")
	}
	if got := scopes.seeded(t, s.driver.groupScope).Records; len(got) != 1 || got[0].Output != "kept" {
		t.Fatalf("rotated seed = %+v", got)
	}
	if got := s.driver.drv.Snapshot().OutputLedger.Records; len(got) != 1 || got[0].Output != "kept" {
		t.Fatalf("rotated driver records = %+v", got)
	}
}

func TestSetConversationSnapshotsAndSeedsSubAgentOutputs(t *testing.T) {
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	oldScope := s.driver.groupScope
	scopes.set(oldScope, agent.SubAgentOutput{AgentID: "child-4", Status: "complete", Output: "kept"})

	s.SetConversation([]agent.Message{userMsg("new conversation")})
	if s.driver.groupScope == oldScope {
		t.Fatal("SetConversation reused the old scope")
	}
	snap := s.driver.drv.Snapshot().OutputLedger
	if len(snap.Records) != 1 || snap.Records[0].Output != "kept" {
		t.Fatalf("successor records = %+v", snap.Records)
	}
	if got := scopes.seeded(t, s.driver.groupScope).Records; len(got) != 1 || got[0].Output != "kept" {
		t.Fatalf("successor seed = %+v", got)
	}
}

func TestSwapFallsBackWhenOldScopeReleased(t *testing.T) {
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	setSubAgentOutputs(s, outputLedger(4, agent.SubAgentOutput{AgentID: "child-4", Status: "complete", Output: "kept"}))
	scopes.releaseAll()

	s.SetConversation([]agent.Message{userMsg("new conversation")})
	snap := s.driver.drv.Snapshot().OutputLedger
	if len(snap.Records) != 1 || snap.Records[0].Output != "kept" {
		t.Fatalf("fallback records = %+v", snap.Records)
	}
}

func TestRetiredSnapshotPersistsSubAgentOutputs(t *testing.T) {
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store})
	meta := runSessionMeta{id: "retired", modelID: "test", cacheKey: "cache"}
	snap := agent.DriverSnapshot{
		Lineage:      lineageOf(userMsg("retired")),
		OutputLedger: *outputLedger(6, agent.SubAgentOutput{AgentID: "child-6", Status: "complete", Output: "kept"}),
	}
	if err := s.saveSnapshotAs(meta, snap); err != nil {
		t.Fatalf("saveSnapshotAs() = %v", err)
	}
	saved, err := store.Load("retired")
	if err != nil {
		t.Fatalf("Load retired snapshot: %v", err)
	}
	if saved.SubAgentOutputs == nil || len(saved.SubAgentOutputs.Records) != 1 || saved.SubAgentOutputs.Records[0].Output != "kept" {
		t.Fatalf("retired outputs = %+v", saved.SubAgentOutputs)
	}

	snap.OutputLedger = agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 7}
	if err := s.saveSnapshotAs(meta, snap); err != nil {
		t.Fatalf("saveSnapshotAs() = %v", err)
	}
	saved, err = store.Load("retired")
	if err != nil {
		t.Fatalf("Load retired snapshot: %v", err)
	}
	if saved.SubAgentOutputs != nil {
		t.Fatalf("retired outputs without records = %+v, want none", saved.SubAgentOutputs)
	}
}

func TestSaveAfterScopeReleaseKeepsLastKnownSubAgentOutputs(t *testing.T) {
	store := newMockSessionStore()
	store.loadedSessions["saved"] = session.Session{
		ID:              "saved",
		Model:           "test",
		Lineage:         lineageOf(userMsg("hi")),
		SubAgentOutputs: outputLedger(4, agent.SubAgentOutput{AgentID: "child-4", Status: "complete", Output: "kept"}),
	}
	scopes := newTestOutputScopes()
	s := testNewSession(t, Dependencies{
		SessionStore:            store,
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	if err := s.loadSession(context.Background(), "saved"); err != nil {
		t.Fatalf("loadSession() = %v", err)
	}
	scopes.releaseAll()
	s.Close(context.Background())
	if got := store.savedSessions["saved"].SubAgentOutputs; got == nil || len(got.Records) != 1 || got.Records[0].Output != "kept" {
		t.Fatalf("saved outputs after scope release = %+v", got)
	}
}

func TestSubAgentOutputsRoundTripThroughSessionStore(t *testing.T) {
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() = %v", err)
	}
	s := testNewSession(t, Dependencies{SessionStore: store})
	setSubAgentOutputs(s, outputLedger(8, agent.SubAgentOutput{AgentID: "child-8", Status: "complete", Output: "kept"}))
	if err := s.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v", err)
	}
	id := s.SessionID()
	loaded, err := store.Load(id)
	if err != nil {
		t.Fatalf("store.Load() = %v", err)
	}
	if loaded.SubAgentOutputs == nil || len(loaded.SubAgentOutputs.Records) != 1 || loaded.SubAgentOutputs.Records[0].Output != "kept" {
		t.Fatalf("loaded outputs = %+v", loaded.SubAgentOutputs)
	}

	scopes := newTestOutputScopes()
	reopened := testNewSession(t, Dependencies{
		SessionStore:            store,
		OpenGroupScope:          scopes.open,
		SeedSubAgentOutputs:     scopes.seed,
		SnapshotSubAgentOutputs: scopes.snapshot,
	})
	if err := reopened.loadSession(context.Background(), id); err != nil {
		t.Fatalf("loadSession() = %v", err)
	}
	if got := scopes.seeded(t, reopened.driver.groupScope).Records; len(got) != 1 || got[0].AgentID != "child-8" {
		t.Fatalf("reopened seed = %+v", got)
	}

	setSubAgentOutputs(reopened, &agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 77})
	if err := reopened.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v", err)
	}
	reloaded, err := store.Load(id)
	if err != nil {
		t.Fatalf("store.Load() = %v", err)
	}
	if reloaded.SubAgentOutputs != nil {
		t.Fatalf("floor-only ledger persisted as %+v, want no key", reloaded.SubAgentOutputs)
	}
}
