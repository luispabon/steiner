package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
)

func TestInvokeSkillRefusalRestoresDraftAndImages(t *testing.T) {
	t.Parallel()
	ctrl := &recordingSkillInvoker{invokeErr: errors.New("load skill plan: missing")}
	m := newModel(Config{
		SkillNames: []string{"plan"},
		Controller: ctrl,
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
	m.imageMarkers = []imageMarker{{
		label: "[img-1]",
		image: agent.ImageBlock{MediaType: "image/png", Data: "aW1n"},
	}}

	m.input.SetValue("/plan ship it [img-1]")
	m = updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})

	got := stripANSI(m.content.String(400))
	if !strings.Contains(got, "load skill plan: missing") {
		t.Fatalf("content = %q, want the refusal error", got)
	}
	if strings.Contains(got, "/plan ship it") {
		t.Fatalf("content = %q, want no user line for a refused invocation", got)
	}
	if m.input.Value() != "/plan ship it [img-1]" {
		t.Fatalf("input value = %q, want the exact refused draft", m.input.Value())
	}
	if len(m.imageMarkers) != 1 || m.imageMarkers[0].label != "[img-1]" {
		t.Fatalf("image markers = %+v, want the refused draft images kept", m.imageMarkers)
	}
}

func TestInvokeSkillQueuedWarningPresentsSubmission(t *testing.T) {
	t.Parallel()
	cwarn := &interactive.SkillInvocationQueuedError{Err: errors.New("load skill plan: missing")}
	ctrl := &recordingSkillInvoker{invokeErr: cwarn}
	m := newModel(Config{
		SkillNames: []string{"plan"},
		Controller: ctrl,
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
	m.imageMarkers = []imageMarker{{
		label: "[img-1]",
		image: agent.ImageBlock{MediaType: "image/png", Data: "aW1n"},
	}}
	m.input.SetValue("/plan ship it [img-1]")

	updated, cmd := m.executeInvokeSkillAction("plan", "ship it [img-1]")
	m = updated.(*Model)

	if cmd == nil {
		t.Fatal("queued invocation returned no session command")
	}
	got := stripANSI(m.content.String(400))
	if !strings.Contains(got, "skill invocation queued with warnings: load skill plan: missing") {
		t.Fatalf("content = %q, want the queued warning", got)
	}
	if !strings.Contains(got, "/plan ship it [img-1]") {
		t.Fatalf("content = %q, want the accepted invocation presented", got)
	}
	if m.input.Value() != "" || len(m.imageMarkers) != 0 {
		t.Fatalf("accepted warning left draft: input=%q markers=%d, want cleared", m.input.Value(), len(m.imageMarkers))
	}
	if !m.rootTurnActive || m.sessionStartedAt == nil {
		t.Fatalf("accepted warning did not begin the turn: rootTurnActive=%v sessionStartedAt=%v", m.rootTurnActive, m.sessionStartedAt)
	}
}

func TestInvokeSkillRefusalRollsBackBegunTurn(t *testing.T) {
	t.Parallel()
	started := time.Now().Add(-time.Minute)
	cases := []struct {
		name          string
		previousTurn  bool
		wantClockKept bool
	}{
		{name: "idle existing session keeps its clock", previousTurn: false, wantClockKept: true},
		{name: "active existing session keeps its turn", previousTurn: true, wantClockKept: true},
		{name: "fresh session rolls back its clock", previousTurn: false, wantClockKept: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctrl := &recordingSkillInvoker{invokeErr: errors.New("mode switch refused")}
			m := newModel(Config{
				SkillNames: []string{"plan"},
				Controller: ctrl,
			}, nil)
			m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
			if tc.wantClockKept {
				m.sessionStartedAt = &started
			}
			m.rootTurnActive = tc.previousTurn
			m.input.SetValue("/plan ship it")

			updated, cmd := m.executeInvokeSkillAction("plan", "ship it")
			m = updated.(*Model)

			if cmd != nil {
				t.Fatal("refused invocation returned a session command")
			}
			if m.rootTurnActive != tc.previousTurn {
				t.Fatalf("rootTurnActive = %v, want %v after rollback", m.rootTurnActive, tc.previousTurn)
			}
			if tc.wantClockKept {
				if m.sessionStartedAt == nil || !m.sessionStartedAt.Equal(started) {
					t.Fatalf("sessionStartedAt = %v, want the existing session clock", m.sessionStartedAt)
				}
			} else if m.sessionStartedAt != nil {
				t.Fatalf("sessionStartedAt = %v, want the begun session clock rolled back", m.sessionStartedAt)
			}
			if m.input.Value() != "/plan ship it" {
				t.Fatalf("input value = %q, want the refused draft restored", m.input.Value())
			}
			if strings.Contains(stripANSI(m.content.String(400)), "/plan ship it") {
				t.Fatalf("content = %q, want no user line for a refused invocation", m.content.String(400))
			}
		})
	}
}
