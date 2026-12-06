package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

func TestWorkflowHandoffModalHeaderText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		next     string
		wantText string
	}{
		{
			name:     "implement workflow",
			next:     "implement",
			wantText: "Continue to implementation?",
		},
		{
			name:     "review workflow",
			next:     "review",
			wantText: "Continue to review?",
		},
		{
			name:     "default workflow",
			next:     "custom",
			wantText: "Continue to the next workflow?",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})

			payload := output.WorkflowHandoffEvent{
				Next:    tt.next,
				Target:  "test-target",
				Message: "",
			}
			selection := interactive.WorkflowHandoffModelSelection{
				ModelAlias:  "gpt-4",
				SourceLabel: "openai",
			}
			m.workflowHandoff = openWorkflowHandoffModal(m.width, m.height, payload, selection)

			rendered := stripANSI(m.renderWorkflowHandoffModal())

			if !strings.Contains(rendered, tt.wantText) {
				t.Errorf("modal header = %q, want to contain %q", rendered, tt.wantText)
			}
		})
	}
}

func TestWorkflowHandoffModalWarningText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		next     string
		wantText string
	}{
		{
			name:     "implement job name",
			next:     "implement",
			wantText: "This will clear the context and start the 'implement' job",
		},
		{
			name:     "review job name",
			next:     "review",
			wantText: "This will clear the context and start the 'review' job",
		},
		{
			name:     "custom job name",
			next:     "custom-workflow",
			wantText: "This will clear the context and start the 'custom-workflow' job",
		},
		{
			name:     "empty job name defaults to workflow",
			next:     "",
			wantText: "This will clear the context and start the 'workflow' job",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newModel(Config{}, nil)
			m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})

			payload := output.WorkflowHandoffEvent{
				Next:    tt.next,
				Target:  "test-target",
				Message: "",
			}
			selection := interactive.WorkflowHandoffModelSelection{
				ModelAlias:  "gpt-4",
				SourceLabel: "openai",
			}
			m.workflowHandoff = openWorkflowHandoffModal(m.width, m.height, payload, selection)

			rendered := stripANSI(m.renderWorkflowHandoffModal())

			if !strings.Contains(rendered, tt.wantText) {
				t.Errorf("warning text = %q, want to contain %q", rendered, tt.wantText)
			}
		})
	}
}

func TestWorkflowHandoffModalBoldLabels(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})

	payload := output.WorkflowHandoffEvent{
		Next:    "implement",
		Target:  "test-target",
		Message: "",
	}
	selection := interactive.WorkflowHandoffModelSelection{
		ModelAlias:  "gpt-4",
		SourceLabel: "openai",
	}
	m.workflowHandoff = openWorkflowHandoffModal(m.width, m.height, payload, selection)

	// Render the modal with ANSI codes intact
	rendered := m.renderWorkflowHandoffModal()

	// Check for bold formatting in the output (ANSI bold is \x1b[1m)
	if !strings.Contains(rendered, "Model:") {
		t.Errorf("modal should contain 'Model:' label")
	}
	if !strings.Contains(rendered, "Planning folder:") {
		t.Errorf("modal should contain 'Planning folder:' label")
	}

	// Also check that the stripped version contains these labels
	stripped := stripANSI(rendered)
	if !strings.Contains(stripped, "Model:") {
		t.Errorf("stripped modal should contain 'Model:' label")
	}
	if !strings.Contains(stripped, "Planning folder:") {
		t.Errorf("stripped modal should contain 'Planning folder:' label")
	}

	// Verify the bold SGR code (\x1b[1m) immediately precedes each label; the modal
	// always emits unrelated ANSI (borders, colors), so presence of any ANSI byte is
	// not sufficient to prove Bold is applied to these labels specifically.
	if !strings.Contains(rendered, "\x1b[1mModel:") {
		t.Errorf("modal should render 'Model:' label with bold SGR code, got: %q", rendered)
	}
	if !strings.Contains(rendered, "\x1b[1mPlanning folder:") {
		t.Errorf("modal should render 'Planning folder:' label with bold SGR code, got: %q", rendered)
	}
}

func TestWorkflowHandoffModalModelLineRendering(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		modelAlias  string
		sourceLabel string
		wantLine    string
	}{
		{
			name:        "source label is omitted",
			modelAlias:  "gpt-4",
			sourceLabel: "openai",
			wantLine:    "Model: gpt-4",
		},
		{
			name:        "handoff default source is omitted",
			modelAlias:  "opus",
			sourceLabel: "from handoff default",
			wantLine:    "Model: opus",
		},
		{
			name:        "current session source is omitted",
			modelAlias:  "session-model",
			sourceLabel: "current session",
			wantLine:    "Model: session-model",
		},
		{
			name:        "model alias only",
			modelAlias:  "claude-3",
			sourceLabel: "",
			wantLine:    "Model: claude-3",
		},
		{
			name:        "empty model alias",
			modelAlias:  "",
			sourceLabel: "",
			wantLine:    "Model:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			payload := output.WorkflowHandoffEvent{
				Next:    "implement",
				Target:  "test-target",
				Message: "",
			}
			selection := interactive.WorkflowHandoffModelSelection{
				ModelAlias:  tt.modelAlias,
				SourceLabel: tt.sourceLabel,
			}
			m := newModel(Config{}, nil)
			m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})
			m.workflowHandoff = openWorkflowHandoffModal(m.width, m.height, payload, selection)

			if got := stripANSI(m.workflowHandoff.modelLine()); got != tt.wantLine {
				t.Errorf("model line = %q, want %q", got, tt.wantLine)
			}

			rendered := stripANSI(m.renderWorkflowHandoffModal())
			if !strings.Contains(rendered, tt.wantLine) {
				t.Errorf("rendered dialog = %q, want model line %q", rendered, tt.wantLine)
			}
			if tt.sourceLabel != "" && strings.Contains(rendered, tt.sourceLabel) {
				t.Errorf("rendered dialog = %q, want source label %q omitted", rendered, tt.sourceLabel)
			}
		})
	}
}

func TestWorkflowHandoffModalPlanningFolder(t *testing.T) {
	t.Parallel()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 24})

	payload := output.WorkflowHandoffEvent{
		Next:    "implement",
		Target:  ".project_planning/2026-06-16_my-feature",
		Message: "",
	}
	selection := interactive.WorkflowHandoffModelSelection{
		ModelAlias:  "gpt-4",
		SourceLabel: "openai",
	}
	m.workflowHandoff = openWorkflowHandoffModal(m.width, m.height, payload, selection)

	rendered := stripANSI(m.renderWorkflowHandoffModal())

	if !strings.Contains(rendered, "Planning folder:") {
		t.Errorf("modal should contain 'Planning folder:' label")
	}
	if !strings.Contains(rendered, ".project_planning/2026-06-16_my-feature") {
		t.Errorf("modal should contain the target path")
	}
}

func TestWorkflowHandoffModalWithAttachedPickerKeepsLineWidthsBounded(t *testing.T) {
	t.Parallel()
	useTrueColor(t)
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})

	payload := output.WorkflowHandoffEvent{
		Next:    "implement",
		Target:  ".project_planning/2026-06-23_charm-tui-v2",
		Message: "handoff now",
	}
	selection := interactive.WorkflowHandoffModelSelection{
		ModelAlias:  "deepseek-v4-flash",
		SourceLabel: "default",
	}
	m.workflowHandoff = openWorkflowHandoffModal(m.width, m.height, payload, selection)
	m.modelPicker = m.modelPicker.OpenForWorkflowHandoff(
		"Select model for implementation",
		[]string{"deepseek-v4-flash", "deepseek-v4-pro-think-max", "deepseek-v4-pro-think-std"},
		"deepseek-v4-flash",
	)
	m.modelPicker.width = m.width
	m.modelPicker.height = m.height

	attached := m.modelPicker.ViewAttached(m.workflowHandoff.InnerWidth())
	for _, line := range strings.Split(attached, "\n") {
		if lipgloss.Width(line) > m.workflowHandoff.InnerWidth() {
			t.Fatalf("attached picker line width = %d, want <= %d for line %q", lipgloss.Width(line), m.workflowHandoff.InnerWidth(), stripANSI(line))
		}
	}

	rendered := m.renderWorkflowHandoffModal()
	wantWidth := m.workflowHandoff.overlayWidth()
	for _, line := range strings.Split(rendered, "\n") {
		if lipgloss.Width(line) != wantWidth {
			t.Fatalf("line width = %d, want %d for line %q", lipgloss.Width(line), wantWidth, stripANSI(line))
		}
	}
	if !strings.Contains(stripANSI(rendered), "deepseek-v4-pro-think-max") {
		t.Fatalf("rendered modal = %q, want attached picker content", stripANSI(rendered))
	}
}

func TestWorkflowHandoffModelPickerAppliedAliasIgnoresCatalogCurrent(t *testing.T) {
	useTrueColor(t)
	m := newModel(Config{
		Model: "session-model",
		Entries: []ModelEntry{
			{Ref: "catalog/model", Display: "catalog model", Current: true},
			{Ref: "modal-alias", Display: "modal alias"},
		},
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.workflowHandoff = openWorkflowHandoffModal(m.width, m.height, output.WorkflowHandoffEvent{
		Next:   "implement",
		Target: "target",
	}, interactive.WorkflowHandoffModelSelection{ModelAlias: "modal-alias"})
	m = m.openWorkflowHandoffModelPicker()

	view := m.modelPicker.ViewAttached(m.workflowHandoff.InnerWidth())
	line := modelPickerRowLine(t, view, "catalog model")
	assertModelPickerCell(t, "catalog current before refresh", modelPickerCell(t, line, "catalog model", 0), false, false, m.styles.PaletteItem.GetForeground())
	line = modelPickerRowLine(t, view, "modal alias")
	assertModelPickerCell(t, "modal alias before refresh", modelPickerCell(t, line, "modal alias", 0), true, false, m.styles.PaletteItemCurrent.GetForeground())
	if !m.modelPicker.candidates[0].Current {
		t.Fatal("catalog Current flag was stripped at open")
	}

	m = updateModel(t, m, modelEntriesUpdatedMsg{ok: true, entries: []ModelEntry{
		{Ref: "catalog/model", Display: "catalog refreshed", Current: true},
		{Ref: "modal-alias", Display: "modal refreshed"},
	}})
	view = m.modelPicker.ViewAttached(m.workflowHandoff.InnerWidth())
	line = modelPickerRowLine(t, view, "catalog refreshed")
	assertModelPickerCell(t, "catalog current after refresh", modelPickerCell(t, line, "catalog refreshed", 0), false, false, m.styles.PaletteItem.GetForeground())
	line = modelPickerRowLine(t, view, "modal refreshed")
	assertModelPickerCell(t, "modal alias after refresh", modelPickerCell(t, line, "modal refreshed", 0), true, false, m.styles.PaletteItemCurrent.GetForeground())
	if !m.modelPicker.candidates[0].Current {
		t.Fatal("catalog Current flag was stripped by ReplaceEntries")
	}
}

func TestWorkflowHandoffModelPickerEmptyAliasMarksNothingCurrent(t *testing.T) {
	useTrueColor(t)
	m := newModel(Config{
		Model: "session-model",
		Entries: []ModelEntry{
			{Ref: "catalog/model", Display: "catalog model", Current: true},
			{Ref: "other", Display: "other model"},
		},
	}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m.workflowHandoff = openWorkflowHandoffModal(m.width, m.height, output.WorkflowHandoffEvent{
		Next:   "implement",
		Target: "target",
	}, interactive.WorkflowHandoffModelSelection{})
	m = m.openWorkflowHandoffModelPicker()

	view := m.modelPicker.ViewAttached(m.workflowHandoff.InnerWidth())
	for _, name := range []string{"catalog model", "other model"} {
		line := modelPickerRowLine(t, view, name)
		assertModelPickerCell(t, name+" with empty alias", modelPickerCell(t, line, name, 0), false, false, m.styles.PaletteItem.GetForeground())
	}
}
