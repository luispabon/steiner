package tui

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

func pinTestModel(t *testing.T, height int) (*Model, *toolCallSegment) {
	t.Helper()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: height})
	tool := &toolCallSegment{tool: "bash", callID: "call", collapsed: false, body: "one\ntwo\nthree\nfour\nfive\nsix\nseven"}
	m.content.segments = []contentSegment{{kind: segmentToolCall, toolData: tool, renderDirty: true}}
	m.content.gen++
	m.syncViewport()
	return m, tool
}

func TestCollapsePinsToolHeader(t *testing.T) {
	m, tool := pinTestModel(t, 14)
	m.autoScroll = false
	m.viewport.SetYOffset(0)
	m.autoScroll = true
	line, ok := m.content.contentLineForSegmentRow(0, 0)
	if !ok {
		t.Fatal("tool header line missing")
	}
	before := m.screenYAtContentLine(line)
	if !m.performToggle(toggleTarget{kind: toggleTool, tool: tool}, 5, before) {
		t.Fatal("collapse failed")
	}
	if got := m.screenYAtContentLine(line); got != before {
		t.Fatalf("header screen row = %d, want %d", got, before)
	}
	if !m.pin.active {
		t.Fatal("collapse did not retain a pin")
	}
	if !m.autoScroll {
		t.Fatal("collapse disabled following")
	}
}

func TestCollapseShortTranscriptKeepsHeaderRow(t *testing.T) {
	m, tool := pinTestModel(t, 40)
	m.syncViewport()
	if m.contentTopPad == 0 {
		t.Fatal("expected a short transcript top pad")
	}
	line, _ := m.content.contentLineForSegmentRow(0, 0)
	before := m.screenYAtContentLine(line)
	m.performToggle(toggleTarget{kind: toggleTool, tool: tool}, 5, before)
	if got := m.screenYAtContentLine(line); got != before {
		t.Fatalf("header row moved from %d to %d", before, got)
	}
}

func TestCollapseWhileFollowingKeepsFollow(t *testing.T) {
	m, tool := pinTestModel(t, 14)
	m.autoScroll = false
	m.viewport.SetYOffset(0)
	m.autoScroll = true
	line, _ := m.content.contentLineForSegmentRow(0, 0)
	before := m.screenYAtContentLine(line)
	m.performToggle(toggleTarget{kind: toggleTool, tool: tool}, 5, before)
	if !m.pin.active || !m.autoScroll || m.screenYAtContentLine(line) != before {
		t.Fatal("collapse did not preserve the pinned following view")
	}
	padBefore := len(m.viewport.Lines()) - m.contentTopPad - len(m.bgFormat.lines)
	if padBefore <= 0 {
		t.Fatal("collapse did not add a bottom pad")
	}
	m.content.segments = append(m.content.segments, contentSegment{kind: segmentPlain, text: "streamed output row", renderDirty: true})
	m.content.gen++
	m.syncViewport()
	line, _ = m.content.contentLineForSegmentRow(0, 0)
	if got := m.screenYAtContentLine(line); got != before {
		t.Fatalf("header moved after output: row=%d want=%d", got, before)
	}
	padAfter := len(m.viewport.Lines()) - m.contentTopPad - len(m.bgFormat.lines)
	if padAfter >= padBefore {
		t.Fatalf("bottom pad did not shrink: before=%d after=%d", padBefore, padAfter)
	}
}

func TestPinnedPadIsNotContentOrSelectable(t *testing.T) {
	m, tool := pinTestModel(t, 14)
	m.autoScroll = false
	m.viewport.SetYOffset(0)
	m.autoScroll = true
	line, _ := m.content.contentLineForSegmentRow(0, 0)
	m.performToggle(toggleTarget{kind: toggleTool, tool: tool}, 5, m.screenYAtContentLine(line))
	padLine := len(m.bgFormat.lines)
	if !m.isPinPadLine(padLine) {
		t.Fatal("bottom pad line was not identified")
	}
	if _, _, ok := m.content.segmentAtContentLine(padLine); ok {
		t.Fatal("bottom pad resolved to a segment")
	}
	padScreenRow := m.screenYAtContentLine(padLine)
	if m.handleLeftClick(5, padScreenRow) {
		t.Fatal("click on bottom pad toggled an item")
	}
	if _, ok := m.nearestMappableContentLine(m.bgFormat.lines, padLine); !ok {
		t.Fatal("pad did not snap to real content")
	}
}

func TestExpandWhileFollowingKeepsFollow(t *testing.T) {
	m, tool := pinTestModel(t, 14)
	tool.collapsed = true
	m.content.segments[0].renderDirty = true
	m.content.gen++
	m.syncViewport()
	m.autoScroll = true
	line, _ := m.content.contentLineForSegmentRow(0, 0)
	if !m.performToggle(toggleTarget{kind: toggleTool, tool: tool}, 5, m.screenYAtContentLine(line)) {
		t.Fatal("expand failed")
	}
	if !m.autoScroll || !m.viewport.AtBottom() {
		t.Fatal("expand did not preserve following")
	}
}

func TestPinClearsOnWidthChange(t *testing.T) {
	m, tool := pinTestModel(t, 14)
	line, _ := m.content.contentLineForSegmentRow(0, 0)
	m.performToggle(toggleTarget{kind: toggleTool, tool: tool}, 5, m.screenYAtContentLine(line))
	if !m.pin.active {
		t.Fatal("test setup did not pin the viewport")
	}
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 14})
	if m.pin.active {
		t.Fatal("width change retained the pin")
	}
}
