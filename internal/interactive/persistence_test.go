package interactive

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
)

func TestSaveSessionPersistsEnabledSkills(t *testing.T) {
	t.Parallel()
	mockStore := newMockSessionStore()
	s := testNewSession(t, Dependencies{
		SessionStore: mockStore,
		SkillNames:   []string{"review", "test", "optimize"},
		Config: config.Config{
			Models: config.ModelsConfig{
				Effective: config.EffectiveModelAssignments{
					DefaultModel:            "test-model",
					ActiveOrchestratorModel: "test-model",
				},
			},
		},
	})

	s.skills.Set("review", true)
	s.skills.Set("optimize", true)

	if err := s.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v, want nil", err)
	}

	saved, ok := mockStore.savedSessions[s.SessionID()]
	if !ok {
		t.Fatalf("savedSessions = %#v, want session %q to be saved", mockStore.savedSessions, s.SessionID())
	}

	if got, want := saved.Skills, []string{"review", "optimize"}; !equal(got, want) {
		t.Fatalf("saved Skills = %v, want %v", got, want)
	}
}

func TestLoadSessionRestoresEnabledSkills(t *testing.T) {
	t.Parallel()
	mockStore := newMockSessionStore()

	mockSession := session.Session{
		ID:     "restore-test",
		Title:  "Restore Test",
		Model:  "test-model",
		Skills: []string{"review", "optimize"},
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{
				{
					ID:       1,
					Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "test"}},
				},
			},
			NextGenerationID: 2,
		},
	}
	mockStore.loadedSessions["restore-test"] = mockSession

	s := testNewSession(t, Dependencies{
		SessionStore: mockStore,
		SkillNames:   []string{"review", "test", "optimize"},
		Config: config.Config{
			Models: config.ModelsConfig{
				Effective: config.EffectiveModelAssignments{
					DefaultModel:            "test-model",
					ActiveOrchestratorModel: "test-model",
				},
			},
			Modes: config.ModesConfig{
				Default: config.ExecutionModePlan,
			},
		},
	})

	if err := s.loadSession(context.Background(), "restore-test"); err != nil {
		t.Fatalf("loadSession() = %v, want nil", err)
	}

	got := s.Skills()
	want := []string{"review", "optimize"}
	if !equal(got, want) {
		t.Fatalf("Skills() after load = %v, want %v", got, want)
	}
}

func TestLoadSessionSilentlyDropsUnknownSkills(t *testing.T) {
	t.Parallel()
	mockStore := newMockSessionStore()

	mockSession := session.Session{
		ID:     "unknown-skills-test",
		Title:  "Unknown Skills Test",
		Model:  "test-model",
		Skills: []string{"review", "unknown-skill", "optimize"},
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{
				{
					ID:       1,
					Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "test"}},
				},
			},
			NextGenerationID: 2,
		},
	}
	mockStore.loadedSessions["unknown-skills-test"] = mockSession

	s := testNewSession(t, Dependencies{
		SessionStore: mockStore,
		SkillNames:   []string{"review", "optimize"},
		Config: config.Config{
			Models: config.ModelsConfig{
				Effective: config.EffectiveModelAssignments{
					DefaultModel:            "test-model",
					ActiveOrchestratorModel: "test-model",
				},
			},
			Modes: config.ModesConfig{
				Default: config.ExecutionModePlan,
			},
		},
	})

	if err := s.loadSession(context.Background(), "unknown-skills-test"); err != nil {
		t.Fatalf("loadSession() = %v, want nil", err)
	}

	got := s.Skills()
	want := []string{"review", "optimize"}
	if !equal(got, want) {
		t.Fatalf("Skills() after load with unknown skills dropped = %v, want %v", got, want)
	}
}

func TestLoadSessionClearsSnapshotStore(t *testing.T) {
	t.Parallel()
	mockStore := newMockSessionStore()
	mockStore.loadedSessions["load-snapshots"] = session.Session{
		ID:    "load-snapshots",
		Title: "Load Snapshots",
		Model: "test-model",
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{
				{
					ID:       1,
					Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "test"}},
				},
			},
			NextGenerationID: 2,
		},
	}

	s := testNewSession(t, Dependencies{SessionStore: mockStore})
	s.SnapshotStore().Store(RequestContextSnapshot{Model: "previous-parent-model"})
	s.SnapshotStore().Store(RequestContextSnapshot{Model: "previous-agent-model", AgentID: "agent-1"})

	if err := s.loadSession(context.Background(), "load-snapshots"); err != nil {
		t.Fatalf("loadSession() = %v, want nil", err)
	}

	if _, ok := s.SnapshotStore().ParentSnapshot(); ok {
		t.Fatal("ParentSnapshot() ok = true after load, want false")
	}
	if _, ok := s.SnapshotStore().AgentSnapshot("agent-1"); ok {
		t.Fatal("AgentSnapshot() ok = true after load, want false")
	}

	s.SnapshotStore().Store(RequestContextSnapshot{Model: "fresh-parent-model"})
	snapshot, ok := s.SnapshotStore().ParentSnapshot()
	if !ok {
		t.Fatal("ParentSnapshot() ok = false after Store, want true")
	}
	if snapshot.Model != "fresh-parent-model" {
		t.Fatalf("parent model = %q, want fresh-parent-model", snapshot.Model)
	}
}

func TestForkSessionCarriesEnabledSkills(t *testing.T) {
	t.Parallel()
	mockStore := newMockSessionStore()
	s := testNewSession(t, Dependencies{
		SessionStore: mockStore,
		SkillNames:   []string{"review", "test", "optimize"},
		Config: config.Config{
			Models: config.ModelsConfig{
				Effective: config.EffectiveModelAssignments{
					DefaultModel:            "test-model",
					ActiveOrchestratorModel: "test-model",
				},
			},
			Modes: config.ModesConfig{
				Default: config.ExecutionModePlan,
			},
		},
	})

	s.mu.Lock()
	s.sessionTitle = "Original Session"
	s.lineage = agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{
				ID:       1,
				Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "test message"}},
			},
		},
		NextGenerationID: 2,
	}
	s.mu.Unlock()

	s.skills.Set("review", true)
	s.skills.Set("optimize", true)

	if err := s.handleForkSession(context.Background()); err != nil {
		t.Fatalf("handleForkSession() = %v, want nil", err)
	}

	if got := s.Skills(); !equal(got, []string{"review", "optimize"}) {
		t.Fatalf("Skills() after fork = %v, want [review optimize]", got)
	}

	if len(mockStore.savedSessions) < 2 {
		t.Fatalf("expected at least 2 sessions saved (original + fork), got %d", len(mockStore.savedSessions))
	}
}

func TestForkSessionPreservesMode(t *testing.T) {
	t.Parallel()
	mockStore := newMockSessionStore()
	s := testNewSession(t, Dependencies{
		SessionStore: mockStore,
		Config: config.Config{
			Models: config.ModelsConfig{
				Effective: config.EffectiveModelAssignments{
					DefaultModel:            "test-model",
					ActiveOrchestratorModel: "test-model",
				},
			},
			Modes: config.ModesConfig{Default: config.ExecutionModeBuild},
		},
	})
	s.mu.Lock()
	s.sessionTitle = "Plan Session"
	s.mode = config.ExecutionModePlan
	s.mu.Unlock()

	if err := s.handleForkSession(context.Background()); err != nil {
		t.Fatalf("handleForkSession() = %v, want nil", err)
	}
	s.mu.RLock()
	got := s.mode
	s.mu.RUnlock()
	if got != config.ExecutionModePlan {
		t.Fatalf("mode after fork = %q, want %q", got, config.ExecutionModePlan)
	}
}

func TestLoadSessionRestoresActiveGenerationBackendState(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	store.loadedSessions["backend-state"] = session.Session{
		ID:    "backend-state",
		Title: "Backend State",
		Model: "test-model",
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{
				{ID: 1, Messages: []agent.Message{userMsg("old")}, BackendState: []byte(`{"generation":"old"}`)},
				{ID: 2, Messages: []agent.Message{userMsg("new")}, BackendState: []byte(`{"generation":"active"}`)},
			},
			NextGenerationID: 3,
		},
	}
	s := testNewSession(t, Dependencies{SessionStore: store, Config: guardTestConfig()})

	if err := s.loadSession(context.Background(), "backend-state"); err != nil {
		t.Fatalf("loadSession() = %v, want nil", err)
	}

	gens := s.lineage.Generations
	if len(gens) != 2 {
		t.Fatalf("generations after load = %+v, want 2", gens)
	}
	if got, want := string(gens[1].BackendState), `{"generation":"active"}`; got != want {
		t.Fatalf("active generation BackendState = %q, want %q", got, want)
	}
	if got, want := string(gens[0].BackendState), `{"generation":"old"}`; got != want {
		t.Fatalf("older generation BackendState = %q, want %q", got, want)
	}
}

func TestLoadSessionByIDRunsResumeCallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tests := []struct {
		name      string
		seed      bool
		mode      string
		sessionID string
		wantErr   bool
		wantCalls int
	}{
		{name: "success", seed: true, sessionID: "resume-callback", wantCalls: 1},
		{name: "missing session", sessionID: "missing-session", wantErr: true},
		{name: "rejected load", seed: true, mode: "bogus", sessionID: "resume-callback", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store, err := session.NewStore(t.TempDir())
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}
			if tc.seed {
				saved := session.Session{
					ID:      tc.sessionID,
					Title:   "Resume Callback",
					Model:   "test-model",
					Mode:    tc.mode,
					Lineage: lineageOf(userMsg("resumed")),
				}
				if err := store.Save(saved); err != nil {
					t.Fatalf("Save(%q): %v", tc.sessionID, err)
				}
			}

			var (
				s        *Session
				calls    int
				lockFree bool
			)
			s = testNewSession(t, Dependencies{
				SessionStore: store,
				Config:       guardTestConfig(),
				OnResume: func() {
					calls++
					lockFree = sessionLockFree(s)
				},
			})

			err = s.LoadSessionByID(ctx, tc.sessionID)
			if (err != nil) != tc.wantErr {
				t.Fatalf("LoadSessionByID() = %v, wantErr %v", err, tc.wantErr)
			}
			if calls != tc.wantCalls {
				t.Fatalf("OnResume calls = %d, want %d", calls, tc.wantCalls)
			}
			if calls > 0 && !lockFree {
				t.Fatal("OnResume ran while the session mutex was held")
			}
		})
	}
}

func TestForkSessionDeepCopiesBackendState(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store, Config: guardTestConfig()})
	const state = `{"session_id":"parent"}`
	seedConversation(s, []agent.Message{userMsg("hi")}, agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{ID: 1, Messages: []agent.Message{userMsg("hi")}, BackendState: []byte(state)},
		},
		NextGenerationID: 2,
	})
	parentID := s.SessionID()
	parentState := s.lineage.Generations[0].BackendState

	if err := s.Handle(context.Background(), ForkSession{}); err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if s.SessionID() == parentID {
		t.Fatal("fork kept parent session ID")
	}
	forkState := s.lineage.Generations[0].BackendState
	if got := string(forkState); got != state {
		t.Fatalf("fork BackendState = %q, want %q", got, state)
	}

	// Mutating the fork's copy must not reach the parent's live or saved state.
	forkState[0] = 'X'
	if got := string(parentState); got != state {
		t.Fatalf("parent live BackendState = %q after fork edit, want %q", got, state)
	}
	if got := string(store.savedSessions[parentID].Lineage.Generations[0].BackendState); got != state {
		t.Fatalf("parent saved BackendState = %q after fork edit, want %q", got, state)
	}
}

func TestForkSavedSessionRejectsUnsupportedLedgerBeforeSideEffects(t *testing.T) {
	store := newMockSessionStore()
	store.loadedSessions["unsupported"] = session.Session{
		ID:    "unsupported",
		Title: "Unsupported",
		Lineage: agent.ConversationLineage{Generations: []agent.ConversationGeneration{{
			ID:       1,
			Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: "keep live state"}},
		}}, NextGenerationID: 2},
		DelegationGroups: &agent.DelegationGroupLedger{Version: 2, Names: []string{"keep-disk"}},
	}
	images := &fakeImageSessionStore{}
	var events []output.Event
	s := testNewSession(t, Dependencies{
		SessionStore: store,
		ImageStore:   images,
		BaseEvents:   output.SinkFunc(func(event output.Event) { events = append(events, event) }),
	})
	beforeID := s.SessionID()
	beforeConversation := s.Conversation()

	if err := s.handleForkSavedSession(context.Background(), "unsupported"); err == nil {
		t.Fatal("handleForkSavedSession succeeded for unsupported ledger")
	}
	if len(store.savedSessions) != 0 {
		t.Fatalf("saved sessions = %#v, want no fork saved", store.savedSessions)
	}
	if len(images.copies) != 0 {
		t.Fatalf("image copies = %#v, want none", images.copies)
	}
	if s.SessionID() != beforeID || !reflect.DeepEqual(s.Conversation(), beforeConversation) {
		t.Fatal("unsupported fork changed live session")
	}
	for _, event := range events {
		if report, ok := event.Payload.(output.ContextReportEvent); ok && strings.Contains(report.Content, "Forked from:") {
			t.Fatal("unsupported fork emitted success notice")
		}
	}
}

func TestNewSessionIdentityMetadata(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	wantRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", root, err)
	}

	t.Run("defaults", func(t *testing.T) {
		t.Parallel()
		s := testNewSession(t, Dependencies{WorkDir: root})
		if got := s.ThreadID(); got != s.SessionID() {
			t.Fatalf("ThreadID() = %q, want the new session ID %q", got, s.SessionID())
		}
		if got := s.ProjectRoot(); got != wantRoot {
			t.Fatalf("ProjectRoot() = %q, want canonical root %q", got, wantRoot)
		}
	})

	t.Run("thread override", func(t *testing.T) {
		t.Parallel()
		s := testNewSession(t, Dependencies{WorkDir: root, ThreadID: "thread-1"})
		if got := s.ThreadID(); got != "thread-1" {
			t.Fatalf("ThreadID() = %q, want thread-1", got)
		}
	})

	t.Run("empty workdir stays empty", func(t *testing.T) {
		t.Parallel()
		s := testNewSession(t, Dependencies{})
		if got := s.ProjectRoot(); got != "" {
			t.Fatalf("ProjectRoot() = %q, want empty", got)
		}
	})
}

func TestNewSessionProjectRootCanonicalizesWorkDir(t *testing.T) {
	t.Parallel()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("EvalSymlinks(temp dir): %v", err)
	}
	realRoot := filepath.Join(parent, "real")
	if err := os.Mkdir(realRoot, 0o755); err != nil {
		t.Fatalf("Mkdir(%q): %v", realRoot, err)
	}
	link := filepath.Join(parent, "link")
	if err := os.Symlink(realRoot, link); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}

	s := testNewSession(t, Dependencies{WorkDir: link})
	if got := s.ProjectRoot(); got != realRoot {
		t.Fatalf("ProjectRoot() = %q, want resolved root %q", got, realRoot)
	}

	// A work dir that cannot be resolved keeps its absolute form.
	missing := filepath.Join(parent, "missing")
	s2 := testNewSession(t, Dependencies{WorkDir: missing})
	if got := s2.ProjectRoot(); got != missing {
		t.Fatalf("ProjectRoot() for missing dir = %q, want absolute %q", got, missing)
	}
}

func TestThreadAndProjectRootSurviveClearAndRotate(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store, WorkDir: t.TempDir(), Config: guardTestConfig()})
	threadID, projectRoot := s.ThreadID(), s.ProjectRoot()

	for _, action := range []Action{ClearConversation{}, RotateSession{}} {
		beforeID := s.SessionID()
		if err := s.Handle(context.Background(), action); err != nil {
			t.Fatalf("Handle(%T) = %v, want nil", action, err)
		}
		if s.SessionID() == beforeID {
			t.Fatalf("%T kept session ID %q, want a fresh identity", action, beforeID)
		}
		if got := s.ThreadID(); got != threadID {
			t.Fatalf("%T ThreadID() = %q, want %q", action, got, threadID)
		}
		if got := s.ProjectRoot(); got != projectRoot {
			t.Fatalf("%T ProjectRoot() = %q, want %q", action, got, projectRoot)
		}

		if err := s.saveSession(); err != nil {
			t.Fatalf("%T saveSession() = %v, want nil", action, err)
		}
		saved, ok := store.savedSessions[s.SessionID()]
		if !ok {
			t.Fatalf("%T did not save session %q", action, s.SessionID())
		}
		if saved.ThreadID != threadID || saved.ProjectRoot != projectRoot {
			t.Fatalf("%T saved thread/project = %q/%q, want %q/%q", action, saved.ThreadID, saved.ProjectRoot, threadID, projectRoot)
		}
	}
}

func TestLoadSessionRestoresThreadAndProjectRoot(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	const storedRoot = "/canonical/elsewhere"
	store.loadedSessions["identity"] = session.Session{
		ID:          "identity",
		Title:       "Identity",
		Model:       "test-model",
		ThreadID:    "thread-loaded",
		ProjectRoot: storedRoot,
		Lineage:     lineageOf(userMsg("hi")),
	}
	root := t.TempDir()
	wantRuntimeRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", root, err)
	}
	s := testNewSession(t, Dependencies{SessionStore: store, WorkDir: root, Config: guardTestConfig()})

	if err := s.Handle(context.Background(), LoadSession{SessionID: "identity"}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got := s.ThreadID(); got != "thread-loaded" {
		t.Fatalf("ThreadID() after load = %q, want thread-loaded", got)
	}
	if got := s.ProjectRoot(); got != wantRuntimeRoot {
		t.Fatalf("ProjectRoot() after load = %q, want the runtime root %q", got, wantRuntimeRoot)
	}

	checkStored := func(action string) {
		t.Helper()
		if got := s.ProjectRoot(); got != wantRuntimeRoot {
			t.Fatalf("%s: ProjectRoot() = %q, want the runtime root %q", action, got, wantRuntimeRoot)
		}
		if err := s.saveSession(); err != nil {
			t.Fatalf("%s: saveSession() = %v, want nil", action, err)
		}
		saved := store.savedSessions[s.SessionID()]
		if saved.ThreadID != "thread-loaded" || saved.ProjectRoot != storedRoot {
			t.Fatalf("%s: saved thread/project = %q/%q, want thread-loaded and the stored root", action, saved.ThreadID, saved.ProjectRoot)
		}
	}
	checkStored("load")

	for _, tc := range []struct {
		name   string
		action Action
	}{
		{name: "clear", action: ClearConversation{}},
		{name: "rotate", action: RotateSession{}},
	} {
		if err := s.Handle(context.Background(), tc.action); err != nil {
			t.Fatalf("Handle(%s) = %v, want nil", tc.name, err)
		}
		checkStored(tc.name)
	}
}

func TestLoadLegacySessionFallsBackToRecordIdentity(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	store.loadedSessions["legacy"] = session.Session{
		ID:      "legacy",
		Title:   "Legacy",
		Model:   "test-model",
		Lineage: lineageOf(userMsg("hi")),
	}
	root := t.TempDir()
	wantRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", root, err)
	}
	s := testNewSession(t, Dependencies{SessionStore: store, WorkDir: root, Config: guardTestConfig()})

	if err := s.Handle(context.Background(), LoadSession{SessionID: "legacy"}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got := s.ThreadID(); got != "legacy" {
		t.Fatalf("ThreadID() after legacy load = %q, want the record ID", got)
	}
	if got := s.ProjectRoot(); got != wantRoot {
		t.Fatalf("ProjectRoot() after legacy load = %q, want the current canonical root %q", got, wantRoot)
	}

	if err := s.saveSession(); err != nil {
		t.Fatalf("saveSession() = %v, want nil", err)
	}
	saved := store.savedSessions["legacy"]
	if saved.ThreadID != "legacy" {
		t.Fatalf("saved ThreadID = %q, want legacy", saved.ThreadID)
	}
	if saved.ProjectRoot != wantRoot {
		t.Fatalf("saved ProjectRoot = %q, want %q", saved.ProjectRoot, wantRoot)
	}
}

func TestRenameSessionPersistsNormalizedTitle(t *testing.T) {
	t.Parallel()
	store := newMockSessionStore()
	s := testNewSession(t, Dependencies{SessionStore: store, Config: guardTestConfig()})

	long := strings.Repeat("word ", 30)
	if err := s.Handle(context.Background(), RenameSession{Title: "  " + long + "  "}); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	want := strings.TrimSpace(session.TitleFromPrompt(long))
	if got := s.SessionTitle(); got != want {
		t.Fatalf("SessionTitle() = %q, want %q", got, want)
	}
	if got, full := len([]rune(s.SessionTitle())), len([]rune(strings.Join(strings.Fields(long), " "))); got >= full {
		t.Fatalf("renamed title length = %d runes, want fewer than the untruncated %d", got, full)
	}
	if got := store.savedSessions[s.SessionID()].Title; got != want {
		t.Fatalf("saved title = %q, want %q", got, want)
	}

	if err := s.Handle(context.Background(), RenameSession{Title: "line one\nline two"}); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	const multiline = "line one line two"
	if got := s.SessionTitle(); got != multiline {
		t.Fatalf("SessionTitle() = %q, want %q", got, multiline)
	}
	if got := store.savedSessions[s.SessionID()].Title; got != multiline {
		t.Fatalf("saved title = %q, want %q", got, multiline)
	}

	if err := s.Handle(context.Background(), RenameSession{Title: "   "}); err == nil {
		t.Fatal("RenameSession with a blank title succeeded, want error")
	}
	if got := s.SessionTitle(); got != multiline {
		t.Fatalf("SessionTitle() after blank rename = %q, want %q", got, multiline)
	}

	if err := s.Handle(context.Background(), LoadSession{SessionID: s.SessionID()}); err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if got := s.SessionTitle(); got != multiline {
		t.Fatalf("SessionTitle() after reload = %q, want %q", got, multiline)
	}
}

// retireLiveDriverWithoutSaving replaces the session's driver and returns the
// identity it retired, without writing a record for that identity.
func retireLiveDriverWithoutSaving(t *testing.T, s *Session) runSessionMeta {
	t.Helper()
	s.mu.Lock()
	retired := s.swapDriverLocked(func() {})
	s.mu.Unlock()
	if retired == nil || retired.retired == nil {
		t.Fatal("swap did not capture a retired identity")
	}
	t.Cleanup(func() { s.retireDriver(retired) })
	return *retired.retired
}

func assertIndexIdentity(t *testing.T, store *session.Store, id, threadID, projectRoot string) {
	t.Helper()
	entries, err := store.List()
	if err != nil {
		t.Fatalf("List() = %v", err)
	}
	for _, entry := range entries {
		if entry.ID != id {
			continue
		}
		if entry.ThreadID != threadID || entry.ProjectRoot != projectRoot {
			t.Fatalf("index %s thread/project = %q/%q, want %q/%q", id, entry.ThreadID, entry.ProjectRoot, threadID, projectRoot)
		}
		return
	}
	t.Fatalf("index has no entry for %s, entries = %+v", id, entries)
}

func TestRetiredDriverSaveWritesCapturedIdentity(t *testing.T) {
	t.Parallel()

	t.Run("absent record", func(t *testing.T) {
		t.Parallel()
		store, err := session.NewStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		s := testNewSession(t, Dependencies{SessionStore: store, WorkDir: t.TempDir(), Config: guardTestConfig()})
		threadID, projectRoot := s.ThreadID(), s.ProjectRoot()
		if threadID == "" || projectRoot == "" {
			t.Fatalf("live identity = %q/%q, want both set", threadID, projectRoot)
		}

		meta := retireLiveDriverWithoutSaving(t, s)
		if meta.threadID != threadID || meta.projectRoot != projectRoot {
			t.Fatalf("captured identity = %q/%q, want %q/%q", meta.threadID, meta.projectRoot, threadID, projectRoot)
		}

		// The live session moves on to other metadata, as a clear or a load does.
		s.mu.Lock()
		s.threadID = "live-thread"
		s.threadProjectRoot = "/live/root"
		s.mu.Unlock()

		lineage := lineageOf(userMsg("retired run"))
		if err := s.saveSnapshotAs(meta, agent.DriverSnapshot{Lineage: lineage}); err != nil {
			t.Fatalf("saveSnapshotAs() = %v, want nil", err)
		}

		stored, err := store.Load(meta.id)
		if err != nil {
			t.Fatalf("Load(%q) = %v", meta.id, err)
		}
		if stored.ThreadID != threadID || stored.ProjectRoot != projectRoot {
			t.Fatalf("stored thread/project = %q/%q, want the captured %q/%q", stored.ThreadID, stored.ProjectRoot, threadID, projectRoot)
		}
		if !reflect.DeepEqual(stored.Lineage, lineage) {
			t.Fatalf("stored lineage = %+v, want the retired snapshot lineage", stored.Lineage)
		}
		assertIndexIdentity(t, store, meta.id, threadID, projectRoot)
	})

	t.Run("existing record keeps stored metadata", func(t *testing.T) {
		t.Parallel()
		store, err := session.NewStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		s := testNewSession(t, Dependencies{SessionStore: store, WorkDir: t.TempDir(), Config: guardTestConfig()})
		meta := retireLiveDriverWithoutSaving(t, s)

		stored := session.Session{
			ID:          meta.id,
			Title:       "Stored",
			Model:       "test-model",
			ThreadID:    "stored-thread",
			ProjectRoot: "/stored/root",
			Lineage:     lineageOf(userMsg("old")),
		}
		if err := store.Save(stored); err != nil {
			t.Fatalf("Save() = %v", err)
		}

		lineage := lineageOf(userMsg("retired run"))
		if err := s.saveSnapshotAs(meta, agent.DriverSnapshot{Lineage: lineage}); err != nil {
			t.Fatalf("saveSnapshotAs() = %v, want nil", err)
		}

		got, err := store.Load(meta.id)
		if err != nil {
			t.Fatalf("Load(%q) = %v", meta.id, err)
		}
		if got.ThreadID != "stored-thread" || got.ProjectRoot != "/stored/root" {
			t.Fatalf("stored thread/project = %q/%q, want the existing record's values", got.ThreadID, got.ProjectRoot)
		}
		if !reflect.DeepEqual(got.Lineage, lineage) {
			t.Fatalf("stored lineage = %+v, want the retired snapshot lineage", got.Lineage)
		}
		assertIndexIdentity(t, store, meta.id, "stored-thread", "/stored/root")
	})

	t.Run("legacy record gains captured metadata", func(t *testing.T) {
		t.Parallel()
		store, err := session.NewStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		s := testNewSession(t, Dependencies{SessionStore: store, WorkDir: t.TempDir(), Config: guardTestConfig()})
		threadID, projectRoot := s.ThreadID(), s.ProjectRoot()
		meta := retireLiveDriverWithoutSaving(t, s)

		legacy := session.Session{
			ID:      meta.id,
			Title:   "Legacy",
			Model:   "test-model",
			Lineage: lineageOf(userMsg("old")),
		}
		if err := store.Save(legacy); err != nil {
			t.Fatalf("Save() = %v", err)
		}

		lineage := lineageOf(userMsg("retired run"))
		if err := s.saveSnapshotAs(meta, agent.DriverSnapshot{Lineage: lineage}); err != nil {
			t.Fatalf("saveSnapshotAs() = %v, want nil", err)
		}

		got, err := store.Load(meta.id)
		if err != nil {
			t.Fatalf("Load(%q) = %v", meta.id, err)
		}
		if got.ThreadID != threadID || got.ProjectRoot != projectRoot {
			t.Fatalf("upgraded thread/project = %q/%q, want the captured %q/%q", got.ThreadID, got.ProjectRoot, threadID, projectRoot)
		}
		assertIndexIdentity(t, store, meta.id, threadID, projectRoot)
	})

	t.Run("cross-project load captures stored thread root", func(t *testing.T) {
		t.Parallel()
		store, err := session.NewStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		root := t.TempDir()
		runtimeRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatalf("EvalSymlinks(%q): %v", root, err)
		}
		s := testNewSession(t, Dependencies{SessionStore: store, WorkDir: root, Config: guardTestConfig()})
		if err := store.Save(session.Session{
			ID:          "cross-root",
			Title:       "Cross Root",
			Model:       "test-model",
			ThreadID:    "thread-elsewhere",
			ProjectRoot: "/canonical/elsewhere",
			Lineage:     lineageOf(userMsg("hi")),
		}); err != nil {
			t.Fatalf("Save() = %v", err)
		}
		if err := s.Handle(context.Background(), LoadSession{SessionID: "cross-root"}); err != nil {
			t.Fatalf("LoadSession: %v", err)
		}
		meta := retireLiveDriverWithoutSaving(t, s)
		if meta.threadID != "thread-elsewhere" || meta.projectRoot != "/canonical/elsewhere" {
			t.Fatalf("captured identity = %q/%q, want the stored thread identity", meta.threadID, meta.projectRoot)
		}
		if got := s.ProjectRoot(); got != runtimeRoot {
			t.Fatalf("ProjectRoot() = %q, want the runtime root %q", got, runtimeRoot)
		}
		lineage := lineageOf(userMsg("late retired save"))
		if err := s.saveSnapshotAs(meta, agent.DriverSnapshot{Lineage: lineage}); err != nil {
			t.Fatalf("saveSnapshotAs() = %v, want nil", err)
		}
		stored, err := store.Load("cross-root")
		if err != nil {
			t.Fatalf("Load(%q) = %v", "cross-root", err)
		}
		if stored.ThreadID != "thread-elsewhere" || stored.ProjectRoot != "/canonical/elsewhere" {
			t.Fatalf("stored thread/project = %q/%q, want the stored thread identity", stored.ThreadID, stored.ProjectRoot)
		}
	})
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
