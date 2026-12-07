package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestCollapseWhileFollowingDoesNotPin(t *testing.T) {
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 14})
	for i := 0; i < 30; i++ {
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentPlain, text: fmt.Sprintf("prior transcript %02d", i), renderDirty: true})
	}
	output := make([]string, 30)
	for i := range output {
		output[i] = fmt.Sprintf("delegation output %02d", i)
	}
	delegation := &delegationDisplayState{agentID: "running", agentType: "explore", taskPreview: "large card", output: strings.Join(output, "\n"), status: "running", collapsed: false}
	m.content.segments = append(m.content.segments, contentSegment{kind: segmentDelegation, delegData: delegation, renderDirty: true})
	m.content.gen++
	m.syncViewport()
	m.autoScroll = true
	m.viewport.GotoBottom()
	target := toggleTarget{kind: toggleDelegation, delegation: delegation}
	line, ok := m.content.contentLineForSegmentRow(len(m.content.segments)-1, 0)
	if !ok {
		t.Fatal("delegation header missing")
	}
	if !m.performToggle(target, 5, m.screenYAtContentLine(line)) {
		t.Fatal("collapse failed")
	}
	assertFollowingNoPinPad(t, m)
	delegation.output += "\nstreamed output after collapse"
	m.content.segments[len(m.content.segments)-1].renderDirty = true
	m.content.gen++
	m.syncViewport()
	assertFollowingNoPinPad(t, m)
}

func TestExpandCollapseWhileFollowingRestoresView(t *testing.T) {
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 14})
	for i := 0; i < 30; i++ {
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentPlain, text: fmt.Sprintf("prior transcript %02d", i), renderDirty: true})
	}
	output := make([]string, 30)
	for i := range output {
		output[i] = fmt.Sprintf("delegation output %02d", i)
	}
	delegation := &delegationDisplayState{agentID: "running", agentType: "explore", taskPreview: "large card", output: strings.Join(output, "\\n"), status: "running", collapsed: true}
	m.content.segments = append(m.content.segments, contentSegment{kind: segmentDelegation, delegData: delegation, renderDirty: true})
	m.content.gen++
	m.syncViewport()
	m.autoScroll = true
	m.viewport.GotoBottom()
	f := pinCase{m: m, target: toggleTarget{kind: toggleDelegation, delegation: delegation}, seg: len(m.content.segments) - 1}
	line := pinFirstLine(t, f)
	left, _ := m.regionXBounds(regionViewport)
	before := visibleViewportRows(m)
	if !m.handleLeftClick(left+5, m.screenYAtContentLine(line)) || delegation.collapsed {
		t.Fatal("header click did not expand delegation")
	}
	assertFollowingNoPinPad(t, m)
	line = pinFirstLine(t, f)
	m.lastToggle.valid = false
	if !m.handleLeftClick(left+5, m.screenYAtContentLine(line)) || !delegation.collapsed {
		t.Fatal("header click did not collapse delegation")
	}
	assertFollowingNoPinPad(t, m)
	m.syncViewport()
	assertFollowingNoPinPad(t, m)
	if got := visibleViewportRows(m); strings.Join(before, "\\n") != strings.Join(got, "\\n") {
		t.Fatal("visible rows after expand, collapse, and idle sync differ from before")
	}
}

func visibleViewportRows(m *Model) []string {
	lines := m.viewport.Lines()
	end := min(m.viewport.YOffset()+m.viewport.Height(), len(lines))
	rows := make([]string, 0, end-m.viewport.YOffset())
	for _, line := range lines[m.viewport.YOffset():end] {
		rows = append(rows, stripANSI(line))
	}
	return rows
}

func assertFollowingNoPinPad(t *testing.T, m *Model) {
	t.Helper()
	if m.pin.active {
		t.Fatal("following toggle left a viewport pin active")
	}
	if !m.autoScroll || !m.viewport.AtBottom() {
		t.Fatal("viewport is not following at the bottom")
	}
	start := m.viewport.YOffset()
	end := min(start+m.viewport.Height(), len(m.viewport.Lines()))
	for screenLine := start; screenLine < end; screenLine++ {
		contentLine := screenLine - m.contentTopPad
		if contentLine >= len(m.bgFormat.lines) {
			t.Fatal("synthetic row is visible after transcript content")
		}
	}
}
