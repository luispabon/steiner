package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func TestFollowingBodyClickWithOffscreenDelegationHeaderDoesNotPin(t *testing.T) {
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 14})
	for i := 0; i < 8; i++ {
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentPlain, text: fmt.Sprintf("prior transcript %02d", i), renderDirty: true})
	}
	output := make([]string, 30)
	for i := range output {
		output[i] = fmt.Sprintf("delegation output %02d", i)
	}
	delegation := &delegationDisplayState{agentID: "large", agentType: "explore", taskPreview: "large card", output: strings.Join(output, "\n"), status: "complete", collapsed: false}
	m.content.segments = append(m.content.segments, contentSegment{kind: segmentDelegation, delegData: delegation, renderDirty: true})
	m.content.gen++
	m.syncViewport()
	m.autoScroll = true
	m.viewport.GotoBottom()

	line, ok := m.content.contentLineForSegmentRow(len(m.content.segments)-1, 30)
	if !ok || line >= len(m.bgFormat.lines) {
		t.Fatal("delegation body row missing")
	}
	if header, _ := m.content.contentLineForSegmentRow(len(m.content.segments)-1, 0); header >= m.viewport.YOffset() {
		t.Fatal("delegation header should be above the viewport")
	}
	if line < m.viewport.YOffset() || line >= m.viewport.YOffset()+m.viewport.Height() {
		t.Fatal("delegation body row should be visible")
	}
	left, _ := m.regionXBounds(regionViewport)
	if !m.handleLeftClick(left+5, m.screenYAtContentLine(line)) {
		t.Fatal("body click did not toggle delegation")
	}
	if !delegation.collapsed {
		t.Fatal("body click did not collapse delegation")
	}
	assertFollowingNoPinPad(t, m)
}

func TestCollapseShortTranscriptWhileFollowingDoesNotPin(t *testing.T) {
	m, tool := pinTestModel(t, 40)
	m.autoScroll = true
	m.viewport.GotoBottom()
	if len(m.bgFormat.lines) >= m.viewport.Height() {
		t.Fatal("test transcript is not shorter than viewport")
	}
	line, ok := m.content.contentLineForSegmentRow(0, 0)
	if !ok || line < m.viewport.YOffset() || line >= m.viewport.YOffset()+m.viewport.Height() {
		t.Fatal("tool header is not visible while following")
	}
	left, _ := m.regionXBounds(regionViewport)
	if !m.handleLeftClick(left+5, m.screenYAtContentLine(line)) {
		t.Fatal("header click did not collapse tool")
	}
	if !tool.collapsed {
		t.Fatal("tool was not collapsed")
	}
	assertFollowingNoPinPad(t, m)
}
