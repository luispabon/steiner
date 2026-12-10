package tui

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/session"
)

func TestSetInitialModeSeedsModel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		initialConfig string
		want          string
	}{
		{name: "seed build on empty config", want: "build"},
		{name: "override plan", initialConfig: "build", want: "plan"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, err := NewApp(Config{InitialMode: tt.initialConfig})
			if err != nil {
				t.Fatal(err)
			}
			app.SetInitialMode(tt.want)

			m := newModel(app.cfg, nil)
			if m.mode != tt.want {
				t.Fatalf("model mode = %q, want %q", m.mode, tt.want)
			}
			if m.sidebar.execMode != tt.want {
				t.Fatalf("sidebar mode = %q, want %q", m.sidebar.execMode, tt.want)
			}
			if m.status.execMode != tt.want {
				t.Fatalf("status mode = %q, want %q", m.status.execMode, tt.want)
			}
		})
	}
}

func TestSetInitialEnabledSkillsSeedsModel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		config  []string
		initial []string
		want    map[string]bool
	}{
		{
			name:    "seed empty on empty config",
			config:  []string{},
			initial: []string{},
			want:    map[string]bool{},
		},
		{
			name:    "seed skills when present in config",
			config:  []string{"sql", "python", "bash"},
			initial: []string{"sql", "bash"},
			want: map[string]bool{
				"sql":    true,
				"python": false,
				"bash":   true,
			},
		},
		{
			name:    "ignore unknown skills",
			config:  []string{"sql", "python"},
			initial: []string{"sql", "unknown"},
			want: map[string]bool{
				"sql":    true,
				"python": false,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, err := NewApp(Config{
				SkillNames:           tt.config,
				InitialEnabledSkills: tt.initial,
			})
			if err != nil {
				t.Fatal(err)
			}

			m := newModel(app.cfg, nil)
			if len(m.enabledSkills) != len(tt.want) {
				t.Fatalf("model enabledSkills len = %d, want %d", len(m.enabledSkills), len(tt.want))
			}
			for name, wantEnabled := range tt.want {
				if got, ok := m.enabledSkills[name]; !ok {
					t.Errorf("skill %q missing from enabledSkills", name)
				} else if got != wantEnabled {
					t.Errorf("skill %q enabled = %v, want %v", name, got, wantEnabled)
				}
			}
		})
	}
}

func TestResumeSeedsInitialModeBeforeToggle(t *testing.T) {
	t.Parallel()
	store := tuiTestSessionStore{}
	sess, err := interactive.NewSession(interactive.Dependencies{
		BaseEvents:   output.NoopSink{},
		SessionStore: store,
		Config: config.Config{
			Modes: config.ModesConfig{Default: config.ExecutionModeBuild},
		},
	})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}

	app, err := NewApp(Config{Controller: sess, InitialMode: "build"})
	if err != nil {
		t.Fatal(err)
	}
	sess.DisplaySink().Set(app.EventSink())
	if err := sess.LoadSessionByID(context.Background(), "id"); err != nil {
		t.Fatalf("LoadSessionByID() error = %v", err)
	}
	if got := sess.Mode(); got != config.ExecutionModePlan {
		t.Fatalf("session mode = %q, want %q", got, config.ExecutionModePlan)
	}

	app.SetInitialMode(string(sess.Mode()))
	m := newModel(app.cfg, app.bridge.Messages())
	if m.mode != "plan" {
		t.Fatalf("model mode = %q, want %q", m.mode, "plan")
	}
	m.executeToggleModeAction()
	if got := sess.Mode(); got != config.ExecutionModeBuild {
		t.Fatalf("session mode after toggle = %q, want %q", got, config.ExecutionModeBuild)
	}
}

func TestPickerResumeRestoresResetBeforeSessionLoaded(t *testing.T) {
	t.Parallel()
	historicalSkill, _ := prompt.RenderSkillActivation("optimize", "tiny skill body")
	store := tuiTestSessionStore{skills: []string{"review"}, historicalSkill: historicalSkill}
	sess, err := interactive.NewSession(interactive.Dependencies{
		BaseEvents: output.NoopSink{}, SessionStore: store, SkillNames: []string{"review", "optimize"},
		Config: config.Config{Modes: config.ModesConfig{Default: config.ExecutionModeBuild}},
	})
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewApp(Config{Controller: sess, SkillNames: []string{"review", "optimize"}, InitialMode: "build"})
	if err != nil {
		t.Fatal(err)
	}
	sess.DisplaySink().Set(app.EventSink())
	m := newModel(app.cfg, app.bridge.Messages())
	m.sessionPicker = m.sessionPicker.Open([]session.IndexEntry{{ID: "id", Title: "saved"}})
	cmd := m.handleSessionPickerKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("picker Enter returned no load command")
	}
	result := cmd()
	if _, ok := result.(sessionLoadedMsg); !ok {
		t.Fatalf("picker load result = %T, want sessionLoadedMsg", result)
	}
	app.bridge.start()
	defer app.bridge.close()
	loaded := false
	deadline := time.After(5 * time.Second)
	for !loaded {
		select {
		case msg := <-app.bridge.Messages():
			if event, ok := msg.(runtimeEventMsg); ok {
				m.applyEvent(event.Event)
				if event.Event.Type == output.EventTypeContextDiagnostics && output.ContextDiagnosticKind(event.Event.Payload) == "session_loaded" {
					loaded = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for session_loaded after picker replay")
		}
	}
	if transcript := stripANSI(m.content.String(80)); !strings.Contains(transcript, "skill optimize enabled") {
		t.Fatalf("transcript = %q, want historical optimize skill status line", transcript)
	}
	if m.mode != "plan" || m.sidebar.execMode != "plan" || m.status.execMode != "plan" {
		t.Fatalf("mode = %q/%q/%q, want plan", m.mode, m.sidebar.execMode, m.status.execMode)
	}
	if !m.enabledSkills["review"] || m.enabledSkills["optimize"] || m.sidebar.activeSkill != "review" {
		t.Fatalf("skills/sidebar = %#v/%q, want review only", m.enabledSkills, m.sidebar.activeSkill)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if sess.Mode() != config.ExecutionModeBuild {
		t.Fatalf("session mode after Shift+Tab = %q, want build", sess.Mode())
	}
	select {
	case msg := <-app.bridge.Messages():
		if event, ok := msg.(runtimeEventMsg); ok {
			m.applyEvent(event.Event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Shift+Tab mode event")
	}
	if m.mode != "build" || m.sidebar.execMode != "build" || m.status.execMode != "build" {
		t.Fatalf("mode after Shift+Tab = %q/%q/%q, want build", m.mode, m.sidebar.execMode, m.status.execMode)
	}
}

func TestResumeResetSurvivesQueuedReplay(t *testing.T) {
	t.Parallel()
	store := tuiTestSessionStore{skills: []string{"review"}}
	sess, err := interactive.NewSession(interactive.Dependencies{
		BaseEvents: output.NoopSink{}, SessionStore: store, SkillNames: []string{"review", "optimize"},
		Config: config.Config{Modes: config.ModesConfig{Default: config.ExecutionModeBuild}},
	})
	if err != nil {
		t.Fatal(err)
	}
	app, err := NewApp(Config{Controller: sess, SkillNames: []string{"review", "optimize"}, InitialMode: "build", InitialEnabledSkills: []string{"optimize"}})
	if err != nil {
		t.Fatal(err)
	}
	sess.DisplaySink().Set(app.EventSink())
	if err := sess.LoadSessionByID(context.Background(), "id"); err != nil {
		t.Fatal(err)
	}
	app.SetInitialMode(string(sess.Mode()))
	app.SetInitialEnabledSkills(sess.Skills())
	m := newModel(app.cfg, app.bridge.Messages())
	app.bridge.start()
	defer app.bridge.close()
	loaded := false
	deadline := time.After(5 * time.Second)
	for !loaded {
		select {
		case msg := <-app.bridge.Messages():
			if event, ok := msg.(runtimeEventMsg); ok {
				m.applyEvent(event.Event)
				if event.Event.Type == output.EventTypeContextDiagnostics && output.ContextDiagnosticKind(event.Event.Payload) == "session_loaded" {
					loaded = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for session_loaded after queued replay")
		}
	}
	if m.mode != "plan" || m.sidebar.execMode != "plan" || m.status.execMode != "plan" {
		t.Fatalf("mode = %q/%q/%q, want plan", m.mode, m.sidebar.execMode, m.status.execMode)
	}
	if !m.enabledSkills["review"] || m.enabledSkills["optimize"] || m.sidebar.activeSkill != "review" {
		t.Fatalf("skills/sidebar = %#v/%q, want review only", m.enabledSkills, m.sidebar.activeSkill)
	}
	m.Update(tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift})
	if sess.Mode() != config.ExecutionModeBuild {
		t.Fatalf("session mode after Shift+Tab = %q, want build", sess.Mode())
	}
	select {
	case msg := <-app.bridge.Messages():
		if event, ok := msg.(runtimeEventMsg); ok {
			m.applyEvent(event.Event)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for Shift+Tab mode event")
	}
	if m.mode != "build" || m.sidebar.execMode != "build" || m.status.execMode != "build" {
		t.Fatalf("mode after Shift+Tab = %q/%q/%q, want build", m.mode, m.sidebar.execMode, m.status.execMode)
	}
}

type tuiTestSessionStore struct {
	skills          []string
	historicalSkill string
}

func (tuiTestSessionStore) Save(session.Session) error {
	return nil
}

func (t tuiTestSessionStore) Load(string) (session.Session, error) {
	return session.Session{
		ID:     "id",
		Mode:   "plan",
		Skills: append([]string(nil), t.skills...),
		Lineage: agent.ConversationLineage{
			Generations: []agent.ConversationGeneration{{
				ID:       1,
				Messages: []agent.Message{{Role: agent.MessageRoleUser, Content: prompt.PrependSkillBlocks([]string{t.historicalSkill}, "previous message")}},
			}},
			NextGenerationID: 2,
		},
	}, nil
}

func (tuiTestSessionStore) List() ([]session.IndexEntry, error) {
	return nil, nil
}

func (tuiTestSessionStore) ReadHistory(string) (string, error) {
	return "", os.ErrNotExist
}
