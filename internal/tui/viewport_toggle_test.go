package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/output"
)

func TestToggleTargetAtTable(t *testing.T) {
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 40})
	tool := &toolCallSegment{tool: "bash", collapsed: true}
	m.showThinking = true
	m.content.showThinking = true
	dd := &delegationDisplayState{collapsed: false, promptText: "prompt", promptCollapsed: true, output: "body"}
	thinking := &thinkingBlockData{collapsed: true, body: "thinking"}
	compaction := &compactionBannerData{expanded: false, label: "compact"}
	m.content.segments = []contentSegment{
		{kind: segmentToolCall, toolData: tool, renderDirty: true},
		{kind: segmentDelegation, delegData: dd, renderDirty: true},
		{kind: segmentThinkingBlock, thinkData: thinking, renderDirty: true},
		{kind: segmentCompactionBanner, compactionData: compaction, renderDirty: true},
	}
	m.content.gen++
	m.syncViewport()
	rows := []struct {
		seg, row int
		kind     toggleKind
		action   toggleAction
		tool     *toolCallSegment
		dd       *delegationDisplayState
	}{
		{0, 0, toggleTool, toggleActionBox, tool, nil},
		{1, 1, toggleDelegation, toggleActionBox, nil, dd},
	}
	for _, tc := range rows {
		line, ok := m.content.contentLineForSegmentRow(tc.seg, tc.row)
		if !ok {
			t.Fatalf("segment %d row %d not found", tc.seg, tc.row)
		}
		target, ok := m.toggleTargetAt(line)
		if !ok || target.kind != tc.kind || target.action != tc.action || target.tool != tc.tool || target.delegation != tc.dd {
			t.Fatalf("target at segment %d row %d = %#v, %v", tc.seg, tc.row, target, ok)
		}
	}
	line, _ := m.content.contentLineForSegmentRow(2, 0)
	if target, ok := m.toggleTargetAt(line); !ok || target.thinking != thinking {
		t.Fatalf("thinking target = %#v, %v", target, ok)
	}
	line, _ = m.content.contentLineForSegmentRow(3, 0)
	if target, ok := m.toggleTargetAt(line); !ok || target.compaction != compaction {
		t.Fatalf("compaction target = %#v, %v", target, ok)
	}
}

func TestModelMouseQuickSecondClickTogglesAgain(t *testing.T) {
	m, tool, x, y := mouseToolHeader(t)
	initial := tool.collapsed
	for i := 0; i < 2; i++ {
		m = updateModel(t, m, mouseClickMsg{x: x, y: y})
		m = updateModel(t, m, mouseReleaseMsg{x: x, y: y})
	}
	if tool.collapsed != initial {
		t.Fatal("two quick clicks did not restore tool state")
	}
	if m.selection.hasSelection() {
		t.Fatal("toggle clicks selected text")
	}
}

func TestModelMouseMultiClickNonToggleRowSelects(t *testing.T) {
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 30})
	m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantChunkEventWithSource(1, "select this assistant text", output.ChunkSourceAssistant)})
	m.syncViewport()
	left, _ := m.regionXBounds(regionViewport)
	line := -1
	for i, s := range m.bgFormat.lines {
		if strings.Contains(stripANSI(s), "select this assistant text") {
			line = i
			break
		}
	}
	if line < 0 {
		t.Fatal("assistant text row not rendered")
	}
	y := m.screenYAtContentLine(line)
	for count := 2; count <= 3; count++ {
		m.clickCount = count - 1
		m.lastClickTime = time.Now()
		m.lastClickPos = selectionPoint{line: y, col: left + 8}
		m = updateModel(t, m, mouseClickMsg{x: left + 8, y: y})
		if !m.selection.hasSelection() {
			t.Fatalf("click count %d did not select", count)
		}
	}
}

func TestModelMouseQuickReclickRepeatsLastTarget(t *testing.T) {
	m, dd, x, _ := delegationPromptTargetModel(t)
	line, _ := m.content.contentLineForSegmentRow(0, delegationPromptHeaderRow(t, m, dd))
	y := m.screenYAtContentLine(line)
	m = updateModel(t, m, mouseClickMsg{x: x, y: y})
	m = updateModel(t, m, mouseReleaseMsg{x: x, y: y})
	if dd.promptCollapsed || dd.collapsed {
		t.Fatal("prompt click did not expand prompt while keeping card open")
	}
	m = updateModel(t, m, mouseClickMsg{x: x, y: y})
	updateModel(t, m, mouseReleaseMsg{x: x, y: y})
	if !dd.promptCollapsed || dd.collapsed {
		t.Fatal("repeat click did not undo prompt toggle")
	}
}

func delegationPromptTargetModel(t *testing.T) (*Model, *delegationDisplayState, int, int) {
	t.Helper()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 40})
	dd := &delegationDisplayState{promptText: "a prompt with content", promptCollapsed: true, collapsed: false}
	m.content.segments = []contentSegment{{kind: segmentDelegation, delegData: dd, renderDirty: true}}
	m.content.gen++
	m.syncViewport()
	l, _ := m.regionXBounds(regionViewport)
	return m, dd, l + 5, 0
}
func delegationPromptHeaderRow(t *testing.T, m *Model, dd *delegationDisplayState) int {
	t.Helper()
	for i, r := range m.content.delegationRows(dd, m.contentRenderWidth()) {
		if r.kind == delegationRowPromptHeader {
			return i
		}
	}
	t.Fatal("prompt header missing")
	return -1
}

func TestToggleMemoInvalidation(t *testing.T) {
	cases := []string{"expired", "moved", "different-row", "scroll", "drag", "jump", "resize", "clear", "regroup", "spinner"}
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			m, tool, x, y := mouseToolHeader(t)
			target := toggleTarget{kind: toggleTool, tool: tool}
			initialCollapsed := tool.collapsed
			m.lastToggle = toggleMemo{target: target, x: x, y: y, at: time.Now(), structureGen: m.content.structureGen, valid: true}
			switch name {
			case "expired":
				m.lastToggle.at = m.lastToggle.at.Add(-time.Second)
			case "scroll":
				m.scrollUp(1)
			case "drag":
				m.mousePressX, m.mousePressY, m.activeRegion = x, y, regionViewport
				m = updateModel(t, m, mouseMotionMsg{x: x + 2, y: y})
			case "jump":
				m.jumpToDelegation(occurrenceKey{})
			case "resize":
				m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 12})
			case "clear":
				m.resetConversationUI()
			case "regroup":
				m.content.structureGen++
			case "spinner":
				m.content.AdvanceCompactionSpinners()
				if !m.lastToggle.valid {
					t.Fatal("spinner invalidated memo")
				}
				return
			}
			if name == "scroll" || name == "drag" || name == "jump" || name == "resize" || name == "clear" {
				if m.lastToggle.valid {
					t.Fatal("memo not invalidated")
				}
				return
			}
			if name == "regroup" {
				if m.lastToggle.structureGen == m.content.structureGen {
					t.Fatal("structure generation did not change")
				}
				return
			}
			if name == "expired" || name == "moved" || name == "different-row" {
				if name == "expired" {
					m = updateModel(t, m, mouseClickMsg{x: x, y: y})
					m = updateModel(t, m, mouseReleaseMsg{x: x, y: y})
					if tool.collapsed == initialCollapsed {
						t.Fatal("expired memo did not toggle the pressed row target")
					}
				}
				if name == "moved" {
					m = updateModel(t, m, mouseClickMsg{x: x, y: y})
					m = updateModel(t, m, mouseReleaseMsg{x: x + 2, y: y})
					if !tool.collapsed {
						t.Fatal("two-column release repeated memo target")
					}
				}
				if name == "different-row" {
					m = updateModel(t, m, mouseClickMsg{x: x, y: y})
					updateModel(t, m, mouseReleaseMsg{x: x, y: y + 1})
					if !tool.collapsed {
						t.Fatal("different-row press repeated memo target")
					}
				}
			}
		})
	}
}

func TestToggleExpanded(t *testing.T) {
	m := newModel(Config{}, nil)
	tool := &toolCallSegment{collapsed: false}
	dd := &delegationDisplayState{collapsed: false, promptCollapsed: false}
	th := &thinkingBlockData{collapsed: false}
	co := &compactionBannerData{expanded: true}
	for _, target := range []toggleTarget{{kind: toggleTool, tool: tool}, {kind: toggleDelegation, delegation: dd}, {kind: toggleDelegation, action: toggleActionPrompt, delegation: dd}, {kind: toggleThinking, thinking: th}, {kind: toggleCompaction, compaction: co}} {
		if !m.toggleExpanded(target) {
			t.Errorf("target not expanded: %#v", target)
		}
	}
}
