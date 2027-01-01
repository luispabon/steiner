package oneshot

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/session"
)

type inputRunner func(ctx context.Context, in PhaseRunInput) (RunResult, error)

func (f inputRunner) RunPhase(ctx context.Context, in PhaseRunInput) (RunResult, error) {
	return f(ctx, in)
}

func (inputRunner) Close() error { return nil }

// closeTrackingRunner records Close and can fail it to exercise the orchestrator's
// abandoned-runner cleanup.
type closeTrackingRunner struct {
	inputRunner
	closed   *bool
	closeErr error
}

func (r closeTrackingRunner) Close() error {
	*r.closed = true
	return r.closeErr
}

func userMessages(texts ...string) []agent.Message {
	out := make([]agent.Message, len(texts))
	for i, text := range texts {
		out[i] = agent.Message{Role: agent.MessageRoleUser, Content: text}
	}
	return out
}

func newPhaseSessionFixture(t *testing.T, runner PhaseRunner) (*Orchestrator, *recordingSessionStore, *ManifestStore, runPhaseParams) {
	t.Helper()
	dir := t.TempDir()
	identity := RunIdentity{ID: "abc123", Slug: "build-parser"}
	lock, err := acquireRunLock(dir, identity, 0)
	if err != nil {
		t.Fatalf("acquireRunLock: %v", err)
	}
	t.Cleanup(func() { _ = lock.Release() })

	var events []evt.Event
	o := newHeartbeatTestOrchestrator(runner, &events)
	sessions := &recordingSessionStore{}
	o.deps.SessionStore = sessions
	o.deps.Task = "build a parser"
	manifest := &Manifest{RunID: "run-1", PhaseStatuses: map[Phase]PhaseStatus{}, PhaseSessionIDs: map[Phase]string{}}
	store := NewManifestStore(filepath.Join(dir, "manifest.json"))
	return o, sessions, store, runPhaseParams{
		InterruptCtx: context.Background(),
		Store:        store,
		Manifest:     manifest,
		Lock:         lock,
		WorktreePath: dir,
		PlanningPath: filepath.Join(dir, "planning"),
		Phase:        PhasePlan,
	}
}

func TestRunPhaseCreatesSessionBeforeRunning(t *testing.T) {
	var (
		calls          int
		idOnDisk       string
		sessionsBefore int
		sessions       *recordingSessionStore
		store          *ManifestStore
	)
	runner := inputRunner(func(_ context.Context, in PhaseRunInput) (RunResult, error) {
		calls++
		disk, err := store.Read()
		if err != nil {
			t.Errorf("read manifest during phase: %v", err)
		}
		idOnDisk = disk.PhaseSessionIDs[PhasePlan]
		sessionsBefore = len(sessions.sessions)
		if in.Session.ID == "" || in.Session.Save == nil {
			t.Errorf("phase session = %+v, want id and save", in.Session)
			return RunResult{}, nil
		}
		snap := agent.DriverSnapshot{Conversation: userMessages("seed", "partial")}
		if err := in.Session.Save(context.Background(), snap); err != nil {
			t.Errorf("Session.Save: %v", err)
		}
		return RunResult{}, errors.New("model exploded")
	})
	o, sessions, store, params := newPhaseSessionFixture(t, runner)

	err := o.runPhase(params)
	if err == nil {
		t.Fatal("runPhase succeeded, want the runner error")
	}
	if calls != 1 {
		t.Fatalf("RunPhase calls = %d, want 1", calls)
	}
	if sessionsBefore != 1 {
		t.Fatalf("sessions saved before RunPhase = %d, want 1", sessionsBefore)
	}
	if len(sessions.sessions) != 1 {
		t.Fatalf("distinct sessions = %d, want 1 (no second session)", len(sessions.sessions))
	}
	saved := sessions.sessions[0]
	if idOnDisk != saved.ID {
		t.Fatalf("manifest session id during phase = %q, want %q", idOnDisk, saved.ID)
	}
	if got := params.Manifest.PhaseSessionIDs[PhasePlan]; got != saved.ID {
		t.Fatalf("manifest session id after failure = %q, want %q", got, saved.ID)
	}
	if got := saved.Lineage.Generations; len(got) != 1 || len(got[0].Messages) != 2 {
		t.Fatalf("partial session lineage = %+v, want the two saved messages kept", saved.Lineage)
	}
}

// TestRunPhaseInputSessionIsPhaseSessionNotRunID proves RunPhase receives the
// phase session ID, which the oneshot history archive is keyed on, not the run ID.
func TestRunPhaseInputSessionIsPhaseSessionNotRunID(t *testing.T) {
	var gotID string
	runner := inputRunner(func(_ context.Context, in PhaseRunInput) (RunResult, error) {
		gotID = in.Session.ID
		return RunResult{}, errors.New("stop after capture")
	})
	o, sessions, _, params := newPhaseSessionFixture(t, runner)

	if err := o.runPhase(params); err == nil {
		t.Fatal("runPhase succeeded, want the runner error")
	}
	if len(sessions.sessions) != 1 {
		t.Fatalf("distinct sessions = %d, want 1", len(sessions.sessions))
	}
	if want := sessions.sessions[0].ID; gotID != want {
		t.Fatalf("RunPhase session id = %q, want phase session %q", gotID, want)
	}
	if gotID == params.Manifest.RunID {
		t.Fatalf("RunPhase session id = run id %q, want the phase session id", gotID)
	}
}

func TestRunPhaseFinalSaveUpdatesSameSession(t *testing.T) {
	runner := inputRunner(func(_ context.Context, _ PhaseRunInput) (RunResult, error) {
		return RunResult{Conversation: userMessages("seed", "done")}, nil
	})
	o, sessions, _, params := newPhaseSessionFixture(t, runner)
	// The phase writes no artifacts, so the boundary check fails after the
	// session has been finalised; the session assertions still hold.
	_ = o.runPhase(params)

	if len(sessions.sessions) != 1 {
		t.Fatalf("distinct sessions = %d, want 1", len(sessions.sessions))
	}
	if got := sessions.sessions[0].Lineage.Generations; len(got) != 1 || len(got[0].Messages) != 2 {
		t.Fatalf("final session lineage = %+v, want the result conversation", sessions.sessions[0].Lineage)
	}
}

type createFailingSessionStore struct{}

var errSessionDiskFull = errors.New("disk full")

func (createFailingSessionStore) Save(session.Session) error { return errSessionDiskFull }

func TestRunPhaseSessionCreateFailureSkipsRunner(t *testing.T) {
	called := false
	runner := inputRunner(func(context.Context, PhaseRunInput) (RunResult, error) {
		called = true
		return RunResult{}, nil
	})
	o, _, _, params := newPhaseSessionFixture(t, runner)
	o.deps.SessionStore = createFailingSessionStore{}

	if err := o.runPhase(params); err == nil {
		t.Fatal("runPhase succeeded, want the session error")
	}
	if called {
		t.Fatal("RunPhase was called after the phase session could not be created")
	}
	if got := params.Manifest.PhaseStatuses[PhasePlan]; got != PhaseStatusFailed {
		t.Fatalf("phase status = %q, want failed", got)
	}
}

func TestRunPhaseClosesRunnerWhenSessionCreateFails(t *testing.T) {
	tests := []struct {
		name     string
		closeErr error
	}{
		{name: "close succeeds"},
		{name: "close error is joined", closeErr: errors.New("close failed")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			closed := false
			runner := closeTrackingRunner{
				inputRunner: func(context.Context, PhaseRunInput) (RunResult, error) {
					t.Error("RunPhase was called after the phase session could not be created")
					return RunResult{}, nil
				},
				closed:   &closed,
				closeErr: tc.closeErr,
			}
			o, _, _, params := newPhaseSessionFixture(t, runner)
			o.deps.SessionStore = createFailingSessionStore{}

			err := o.runPhase(params)
			if !errors.Is(err, errSessionDiskFull) {
				t.Fatalf("runPhase error = %v, want session store failure", err)
			}
			if tc.closeErr != nil && !errors.Is(err, tc.closeErr) {
				t.Fatalf("runPhase error = %v, want it to include the close error", err)
			}
			if !closed {
				t.Fatal("runner was not closed after the phase session could not be created")
			}
		})
	}
}

func TestPhaseSessionPersistsSubAgentOutputs(t *testing.T) {
	sessions := &recordingSessionStore{}
	o := &Orchestrator{deps: Dependencies{SessionStore: sessions, Identity: RunIdentity{ID: "abc123"}, Task: "t"}}
	ps, err := o.newPhaseSession(PhaseImplement, "m")
	if err != nil {
		t.Fatalf("newPhaseSession: %v", err)
	}
	if got := sessions.sessions[0].SubAgentOutputs; got != nil {
		t.Fatalf("new phase session outputs = %+v, want none", got)
	}
	ledger := agent.SubAgentOutputLedger{
		Version:      agent.SubAgentOutputLedgerVersion,
		LastAgentSeq: 2,
		Records:      []agent.SubAgentOutput{{AgentID: "a2", AgentType: "explore", Status: "complete", Output: "found it"}},
	}
	if err := ps.save(context.Background(), agent.DriverSnapshot{Conversation: userMessages("x"), OutputLedger: ledger}); err != nil {
		t.Fatalf("save with outputs: %v", err)
	}
	got := sessions.sessions[0].SubAgentOutputs
	if got == nil || got.Version != ledger.Version || got.LastAgentSeq != ledger.LastAgentSeq || !reflect.DeepEqual(got.Records, ledger.Records) {
		t.Fatalf("saved outputs = %+v, want %+v", got, ledger)
	}
	ledger.Records[0].Output = "changed"
	if got := sessions.sessions[0].SubAgentOutputs.Records[0].Output; got != "found it" {
		t.Fatalf("saved output = %q, want an independent clone", got)
	}

	if err := ps.saveResult(RunResult{Conversation: userMessages("x", "y")}); err != nil {
		t.Fatalf("saveResult with outputs: %v", err)
	}
	if got := sessions.sessions[0].SubAgentOutputs; got == nil || got.Records[0].Output != "found it" {
		t.Fatalf("outputs after final save = %+v, want the saved ledger", got)
	}
	if err := ps.saveResult(RunResult{}); err != nil {
		t.Fatalf("saveResult without conversation: %v", err)
	}
	if got := sessions.sessions[0].SubAgentOutputs; got == nil || got.Records[0].Output != "found it" {
		t.Fatalf("outputs after empty result = %+v, want the saved ledger", got)
	}

	empty := agent.SubAgentOutputLedger{Version: agent.SubAgentOutputLedgerVersion, LastAgentSeq: 2}
	if err := ps.save(context.Background(), agent.DriverSnapshot{Conversation: userMessages("x", "y"), OutputLedger: empty}); err != nil {
		t.Fatalf("save without records: %v", err)
	}
	sess := sessions.sessions[0]
	if sess.SubAgentOutputs != nil {
		t.Fatalf("outputs after empty ledger = %+v, want none", sess.SubAgentOutputs)
	}
	encoded, err := json.Marshal(sess)
	if err != nil {
		t.Fatalf("marshal session: %v", err)
	}
	if strings.Contains(string(encoded), "sub_agent_outputs") {
		t.Fatalf("session JSON = %s, want no sub_agent_outputs key", encoded)
	}
	if err := ps.saveResult(RunResult{Conversation: userMessages("x", "y")}); err != nil {
		t.Fatalf("final save without records: %v", err)
	}
	if got := sessions.sessions[0].SubAgentOutputs; got != nil {
		t.Fatalf("outputs after final save = %+v, want none", got)
	}
}

func TestPhaseSessionPersistsLedger(t *testing.T) {
	sessions := &recordingSessionStore{}
	o := &Orchestrator{deps: Dependencies{SessionStore: sessions, Identity: RunIdentity{ID: "abc123"}, Task: "t"}}
	ps, err := o.newPhaseSession(PhaseImplement, "m")
	if err != nil {
		t.Fatalf("newPhaseSession: %v", err)
	}
	entries := []agent.SubAgentLedgerEntry{{AgentID: "a1", AgentType: "code", ParentCallID: "c1", WorktreePath: "/wt/a1"}}
	steps := []struct {
		name string
		do   func() error
		want []agent.SubAgentLedgerEntry
	}{
		{"snapshot with outstanding ledger", func() error {
			return ps.save(context.Background(), agent.DriverSnapshot{Conversation: userMessages("x"), Ledger: entries})
		}, entries},
		{"final result save keeps ledger", func() error {
			return ps.saveResult(RunResult{Conversation: userMessages("x", "y")})
		}, entries},
		{"snapshot after delivery clears ledger", func() error {
			return ps.save(context.Background(), agent.DriverSnapshot{Conversation: userMessages("x", "y")})
		}, nil},
		{"final result save stays empty", func() error {
			return ps.saveResult(RunResult{Conversation: userMessages("x", "y")})
		}, nil},
	}
	for _, step := range steps {
		if err := step.do(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		if got := sessions.sessions[0].SubAgentLedger; !slices.Equal(got, step.want) {
			t.Fatalf("%s: ledger = %+v, want %+v", step.name, got, step.want)
		}
	}
}
