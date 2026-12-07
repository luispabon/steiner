package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/output"
)

func mouseToolHeader(t *testing.T) (*Model, *toolCallSegment, int, int) {
	t.Helper()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 12})
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewToolCallStartedEvent(1, "bash", "c1", map[string]any{"command": "echo test"})})
	tool := m.content.segments[0].toolData
	if tool == nil {
		t.Fatal("toolData = nil, want standalone tool call")
	}
	m.content.String(m.viewport.Width())
	m.contentTopPad = 0
	line, ok := m.content.contentLineForSegmentRow(0, 0)
	if !ok {
		t.Fatal("tool header line not found")
	}
	m.syncViewport()
	x, _ := m.regionXBounds(regionViewport)
	return m, tool, x + 5, m.screenYAtContentLine(line)
}

func TestModelMouseReleaseWithinOneColumnToggles(t *testing.T) {
	m, tool, x, y := mouseToolHeader(t)
	m = updateModel(t, m, mouseClickMsg{x: x, y: y})
	next, cmd := m.Update(mouseReleaseMsg{x: x + 1, y: y})
	m = next.(*Model)
	if cmd != nil {
		t.Fatal("one-column click returned a copy command")
	}
	if tool.collapsed {
		t.Fatal("tool header did not toggle on one-column click")
	}
	if m.selection.hasSelection() {
		t.Fatal("selection was not cleared after click")
	}
}

func TestModelMouseJitterMotionKeepsFollow(t *testing.T) {
	m, tool, x, y := mouseToolHeader(t)
	m.autoScroll = true
	m = updateModel(t, m, mouseClickMsg{x: x, y: y})
	m = updateModel(t, m, mouseMotionMsg{x: x + 1, y: y})
	if !m.autoScroll || m.dragScrollTicking {
		t.Fatalf("after jitter: autoScroll=%v, dragScrollTicking=%v", m.autoScroll, m.dragScrollTicking)
	}
	updateModel(t, m, mouseReleaseMsg{x: x + 1, y: y})
	if tool.collapsed {
		t.Fatal("tool header did not toggle after jitter motion")
	}
}

func TestModelMouseTwoColumnDragSelects(t *testing.T) {
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 12})
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantChunkEventWithSource(1, "assistant text to select with enough content for a drag selection", output.ChunkSourceAssistant)})
	m.syncViewport()
	left, _ := m.regionXBounds(regionViewport)
	line := -1
	for i, text := range m.bgFormat.lines {
		if text != "" {
			line = i
			break
		}
	}
	if line < 0 {
		t.Fatal("assistant content line not found")
	}
	y := m.screenYAtContentLine(line)
	x := left + 1
	m = updateModel(t, m, mouseClickMsg{x: x, y: y})
	m = updateModel(t, m, mouseMotionMsg{x: x + 2, y: y})
	_, cmd := m.Update(mouseReleaseMsg{x: x + 2, y: y})
	if cmd == nil {
		t.Fatal("two-column drag returned no copy command")
	}
}

func TestMultiClickOnAdjacentToggleRowToggles(t *testing.T) {
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantChunkEventWithSource(1, "assistant text before tool", output.ChunkSourceAssistant)})
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewToolCallStartedEvent(2, "bash", "c1", map[string]any{"command": "echo test"})})
	m.syncViewport()
	var toolLine = -1
	for i := range m.content.segments {
		if m.content.segments[i].toolData != nil {
			toolLine, _ = m.content.contentLineForSegmentRow(i, 0)
		}
	}
	if toolLine < 1 {
		t.Fatal("tool header line missing")
	}
	if _, ok := m.toggleTargetAt(toolLine - 1); ok {
		t.Fatal("expected a non-toggle separator directly above tool header")
	}
	if target, ok := m.toggleTargetAt(toolLine); !ok || target.tool == nil {
		t.Fatal("tool header is not a toggle target")
	}
	var tool *toolCallSegment
	for i := range m.content.segments {
		if m.content.segments[i].toolData != nil {
			tool = m.content.segments[i].toolData
		}
	}
	left, _ := m.regionXBounds(regionViewport)
	ax, ay := left+5, m.screenYAtContentLine(toolLine-1)
	tx, ty := left+5, m.screenYAtContentLine(toolLine)
	m = updateModel(t, m, mouseClickMsg{x: ax, y: ay})
	m = updateModel(t, m, mouseReleaseMsg{x: ax, y: ay})
	next, _ := m.Update(mouseClickMsg{x: tx, y: ty})
	m = next.(*Model)
	if m.clickCount != 1 || !m.selection.active {
		t.Fatalf("toggle press did not start normal press: count=%d selection=%#v", m.clickCount, m.selection)
	}
	next, cmd := m.Update(mouseReleaseMsg{x: tx, y: ty})
	m = next.(*Model)
	if tool.collapsed || cmd != nil || m.selection.hasSelection() {
		t.Fatal("adjacent tool click did not toggle cleanly")
	}
}

func TestModelMouseDragAwayAndBackIsNotClick(t *testing.T) {
	m, tool, x, y := mouseToolHeader(t)
	m = updateModel(t, m, mouseClickMsg{x: x, y: y})
	m = updateModel(t, m, mouseMotionMsg{x: x, y: y + 2})
	m = updateModel(t, m, mouseMotionMsg{x: x, y: y})
	updateModel(t, m, mouseReleaseMsg{x: x, y: y})
	if !tool.collapsed {
		t.Fatal("tool header toggled after drag moved away and returned")
	}
}

func TestModelMouseComposerKeepsExactCellClick(t *testing.T) {
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 12})
	x, _ := m.regionXBounds(regionInput)
	y := m.height - 1 - m.inputChromeHeight(m.contentWidth())
	m = updateModel(t, m, mouseClickMsg{x: x, y: y})
	next, cmd := m.Update(mouseReleaseMsg{x: x + 1, y: y})
	m = next.(*Model)
	if cmd != nil {
		t.Fatal("composer one-column release returned a copy command")
	}
	if m.mousePressX >= 0 {
		t.Fatal("composer press remained active after release")
	}
}
