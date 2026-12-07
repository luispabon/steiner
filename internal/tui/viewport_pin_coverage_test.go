package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

type pinCase struct {
	m      *Model
	target toggleTarget
	seg    int
	row    int
}

func newPinCase(t *testing.T, kind string, height int) pinCase {
	t.Helper()
	m := newModel(Config{}, nil)
	m.showThinking, m.content.showThinking = true, true
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: height})
	for i := 0; i < 12; i++ {
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentPlain, text: fmt.Sprintf("prior transcript %02d", i), renderDirty: true})
	}
	f := pinCase{m: m}
	switch kind {
	case "tool":
		d := &toolCallSegment{tool: "bash", args: "echo target", body: "result one\nresult two", collapsed: false}
		f.target = toggleTarget{kind: toggleTool, tool: d}
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentToolCall, toolData: d, renderDirty: true})
	case "tool group entry":
		a := &toolCallSegment{tool: "bash", args: "echo first", body: "first", collapsed: true}
		d := &toolCallSegment{tool: "bash", args: "echo target", body: "result one\nresult two", collapsed: false}
		g := &toolCallGroupSegment{tool: "bash", entries: []*toolCallSegment{a, d}}
		f.target = toggleTarget{kind: toggleTool, tool: d}
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentToolCallGroup, toolGroupData: g, renderDirty: true})
		f.row, _ = m.content.toolCallGroupEntryTopRow(g, 1, m.contentRenderWidth())
	case "delegation card":
		d := &delegationDisplayState{agentID: "target", agentType: "explore", taskPreview: "target task", promptText: "prompt", output: "output one\noutput two", status: "complete", collapsed: false}
		f.target = toggleTarget{kind: toggleDelegation, delegation: d}
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentDelegation, delegData: d, renderDirty: true})
	case "delegation group entry":
		a := &delegationDisplayState{agentID: "first", agentType: "explore", taskPreview: "first", output: "first", status: "complete", collapsed: true}
		d := &delegationDisplayState{agentID: "target", agentType: "explore", taskPreview: "target", output: "output one\noutput two", status: "complete", collapsed: false}
		g := &delegationGroupSegment{entries: []*delegationDisplayState{a, d}}
		f.target = toggleTarget{kind: toggleDelegation, delegation: d}
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentDelegationGroup, delegGroupData: g, renderDirty: true})
		f.row, _ = m.content.delegationGroupEntryFirstRow(g, 1, m.contentRenderWidth())
	case "thinking":
		d := &thinkingBlockData{collapsed: false, body: "thinking one\nthinking two"}
		f.target = toggleTarget{kind: toggleThinking, thinking: d}
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentThinkingBlock, thinkData: d, renderDirty: true})
	case "compaction":
		d := &compactionBannerData{expanded: true, finished: true, label: "Compaction", summary: "summary one\nsummary two"}
		f.target = toggleTarget{kind: toggleCompaction, compaction: d}
		m.content.segments = append(m.content.segments, contentSegment{kind: segmentCompactionBanner, compactionData: d, renderDirty: true})
	}
	f.seg = len(m.content.segments) - 1
	m.content.gen++
	m.syncViewport()
	return f
}

func pinFirstLine(t *testing.T, f pinCase) int {
	t.Helper()
	line, ok := f.m.content.contentLineForSegmentRow(f.seg, f.row)
	if !ok {
		t.Fatal("target header line missing")
	}
	return line
}

func clickPinTarget(t *testing.T, f pinCase, line int) bool {
	t.Helper()
	y := f.m.screenYAtContentLine(line)
	left, _ := f.m.regionXBounds(regionViewport)
	return f.m.handleLeftClick(left+5, y)
}

func TestClickToggleTwiceRestoresView(t *testing.T) {
	layouts := []string{"following long transcript", "scrolled up mid-transcript", "short transcript with top pad", "scrolled up near the end"}
	kinds := []string{"tool", "tool group entry", "delegation card", "delegation group entry", "thinking", "compaction"}
	for _, layout := range layouts {
		for _, kind := range kinds {
			t.Run(layout+"/"+kind, func(t *testing.T) {
				height := 24
				if layout == "short transcript with top pad" {
					height = 60
				}
				f := newPinCase(t, kind, height)
				m := f.m
				line := pinFirstLine(t, f)
				switch layout {
				case "following long transcript":
					m.autoScroll = true
					m.viewport.GotoBottom()
				case "scrolled up mid-transcript":
					m.autoScroll = false
					m.viewport.SetYOffset(m.viewport.maxYOffset() / 2)
				case "short transcript with top pad":
					m.autoScroll = true
				case "scrolled up near the end":
					m.autoScroll = false
					m.viewport.SetYOffset(max(0, m.viewport.maxYOffset()-2))
				}
				following := layout == "following long transcript" || layout == "short transcript with top pad"
				if following {
					if !m.autoScroll || line < m.viewport.YOffset() || line >= m.viewport.YOffset()+m.viewport.Height() {
						t.Fatal("following setup does not show the target header")
					}
				} else if line < m.viewport.YOffset() || line >= m.viewport.YOffset()+m.viewport.Height() {
					m.viewport.SetYOffset(min(line, m.viewport.maxYOffset()))
				}
				before := visibleViewportRows(m)
				left, _ := m.regionXBounds(regionViewport)
				if !m.handleLeftClick(left+5, m.screenYAtContentLine(line)) || m.toggleExpanded(f.target) {
					t.Fatal("first click did not collapse target")
				}
				if following {
					assertFollowingNoPinPad(t, m)
					newLine := pinFirstLine(t, f)
					m.lastToggle.valid = false
					if !m.handleLeftClick(left+5, m.screenYAtContentLine(newLine)) || !m.toggleExpanded(f.target) {
						t.Fatal("second click did not expand target through hit-testing")
					}
				} else if !clickPinTarget(t, f, line) || !m.toggleExpanded(f.target) {
					t.Fatal("second click did not expand the same target")
				}
				if following {
					assertFollowingNoPinPad(t, m)
				}
				if got := visibleViewportRows(m); strings.Join(before, "\n") != strings.Join(got, "\n") {
					t.Fatalf("visible rows changed after two clicks")
				}
			})
		}
	}
}

func TestCollapseKeepsHeaderRow(t *testing.T) {
	for _, kind := range []string{"tool", "tool group entry", "delegation card", "thinking"} {
		for _, click := range []string{"header", "body"} {
			t.Run(kind+"/"+click, func(t *testing.T) {
				f := newPinCase(t, kind, 24)
				m := f.m
				line := pinFirstLine(t, f)
				m.autoScroll = false
				m.viewport.SetYOffset(min(line, m.viewport.maxYOffset()))
				if click == "body" {
					m.viewport.SetYOffset(min(line+1, m.viewport.maxYOffset()))
					if m.viewport.YOffset() <= line {
						t.Skip("body-row click cannot place the header above this short view")
					}
				}
				before := m.screenYAtContentLine(line)
				auto := m.autoScroll
				row := line
				if click == "body" {
					row++
				}
				if !clickPinTarget(t, f, row) {
					t.Fatal("click did not toggle target")
				}
				want := before
				if click == "body" {
					want = m.viewportContentTopRow()
				}
				if got := m.screenYAtContentLine(line); got != want {
					t.Fatalf("header screen row=%d want=%d", got, want)
				}
				seg, _, ok := m.locateToggleTarget(f.target)
				if !ok || seg != f.seg || m.autoScroll != auto {
					t.Fatal("target identity or follow state changed")
				}
			})
		}
	}
}

func TestPinSurvivesTickAndDebounce(t *testing.T) {
	for _, msg := range []string{"tick", "debounce"} {
		t.Run(msg, func(t *testing.T) {
			f := newPinCase(t, "tool", 14)
			m := f.m
			line := pinFirstLine(t, f)
			m.autoScroll = false
			m.viewport.GotoBottom()
			if !clickPinTarget(t, f, line) || !m.pin.active {
				t.Fatal("collapse did not create a pin")
			}
			seg, row, _ := m.locateToggleTarget(f.target)
			first, _ := m.content.contentLineForSegmentRow(seg, row)
			want := m.screenYAtContentLine(first)
			m.contentDirty = true
			if msg == "tick" {
				m = updateModel(t, m, tickMsg{})
			} else {
				m = updateModel(t, m, syncDebounceFiredMsg{seq: m.syncDebounceSeq})
			}
			seg, row, _ = m.locateToggleTarget(f.target)
			first, _ = m.content.contentLineForSegmentRow(seg, row)
			if got := m.screenYAtContentLine(first); got != want {
				t.Fatalf("pinned row=%d want=%d", got, want)
			}
		})
	}
}

func TestCollapseWhilePinned(t *testing.T) {
	f := newPinCase(t, "tool", 14)
	m := f.m
	line := pinFirstLine(t, f)
	m.autoScroll = false
	m.viewport.GotoBottom()
	if !clickPinTarget(t, f, line) || !m.pin.active {
		t.Fatal("first collapse did not pin")
	}
	second := &thinkingBlockData{collapsed: false, body: "next row one\nnext row two"}
	m.content.segments = append(m.content.segments, contentSegment{kind: segmentThinkingBlock, thinkData: second, renderDirty: true})
	m.content.gen++
	m.syncViewport()
	m.viewport.GotoBottom()
	m.autoScroll = false
	seg := len(m.content.segments) - 1
	secondTarget := toggleTarget{kind: toggleThinking, thinking: second}
	secondLine, _ := m.content.contentLineForSegmentRow(seg, 0)
	m.lastToggle.valid = false
	m.autoScroll = false
	if !clickPinTarget(t, pinCase{m: m, target: secondTarget, seg: seg}, secondLine) {
		t.Fatal("second collapse click did not toggle")
	}
	if !m.pin.active || m.pin.target.thinking != second {
		t.Fatal("second collapse did not replace existing pin")
	}
}

func TestPinClearedOnWidthChangeClearJumpRegroup(t *testing.T) {
	for _, action := range []string{"width", "clear", "jump", "regroup"} {
		t.Run(action, func(t *testing.T) {
			f := newPinCase(t, "tool", 14)
			m := f.m
			line := pinFirstLine(t, f)
			m.autoScroll = false
			m.viewport.GotoBottom()
			if !clickPinTarget(t, f, line) || !m.pin.active {
				t.Fatal("test setup did not create a pin")
			}
			switch action {
			case "width":
				m = updateModel(t, m, tea.WindowSizeMsg{Width: 120, Height: 14})
			case "clear":
				m.resetConversationDisplay()
				m.syncViewport()
			case "jump":
				m.jumpToDelegation(occurrenceKey{})
			case "regroup":
				m.content.structureGen++
				m.syncViewport()
			}
			if m.pin.active {
				t.Fatal("pin survived invalidation")
			}
			if got, want := len(m.viewport.Lines()), m.contentTopPad+len(m.bgFormat.lines); got != want {
				t.Fatalf("viewport lines=%d want=%d", got, want)
			}
		})
	}
}

func TestToggleLeavesRowsAboveUnchanged(t *testing.T) {
	for _, kind := range []string{"tool", "tool group entry", "delegation card", "delegation group entry", "thinking", "compaction"} {
		t.Run(kind, func(t *testing.T) {
			f := newPinCase(t, kind, 50)
			line := pinFirstLine(t, f)
			before := strings.Join(f.m.bgFormat.lines[:line], "\n")
			if !f.m.performToggle(f.target, 5, f.m.screenYAtContentLine(line)) {
				t.Fatal("toggle failed")
			}
			if got := strings.Join(f.m.bgFormat.lines[:line], "\n"); got != before {
				t.Fatal("rows above target changed")
			}
		})
	}
}

func TestPinPadRowsInert(t *testing.T) {
	f := newPinCase(t, "tool", 14)
	m := f.m
	m.autoScroll = false
	m.viewport.GotoBottom()
	m.content.segments = append(m.content.segments, contentSegment{kind: segmentPlain, text: "final transcript text", renderDirty: true})
	m.content.gen++
	m.syncViewport()
	m.viewport.GotoBottom()
	m.autoScroll = false
	line := pinFirstLine(t, f)
	if !clickPinTarget(t, f, line) || !m.pin.active {
		t.Fatal("collapse did not create a pin pad")
	}
	left, _ := m.regionXBounds(regionViewport)
	padY := m.screenYAtContentLine(len(m.bgFormat.lines))
	lastLine := strings.TrimSpace(stripANSI(m.bgFormat.lines[len(m.bgFormat.lines)-1]))
	contentY := m.screenYAtContentLine(len(m.bgFormat.lines) - 2)

	m = updateModel(t, m, mouseClickMsg{x: left + 1, y: contentY})
	m = updateModel(t, m, mouseMotionMsg{x: left + 35, y: padY})
	next, cmd := m.Update(mouseReleaseMsg{x: left + 35, y: padY})
	m = next.(*Model)
	if cmd == nil {
		t.Fatalf("content-to-pad drag returned no copy command, contentY=%d padY=%d selection=%#v", contentY, padY, m.selection)
	}
	got := m.extractViewportText()
	copiedLines := strings.Split(got, "\n")
	if copiedLines[len(copiedLines)-1] != lastLine {
		t.Fatalf("copied text last line %q, want %q", copiedLines[len(copiedLines)-1], lastLine)
	}

	m = updateModel(t, m, mouseClickMsg{x: left + 5, y: padY})
	m = updateModel(t, m, mouseMotionMsg{x: left + 7, y: padY})
	next, cmd = m.Update(mouseReleaseMsg{x: left + 7, y: padY})
	m = next.(*Model)
	if cmd != nil || m.selection.hasSelection() {
		t.Fatal("pad-only drag selected or copied text")
	}

	m.lastToggle = toggleMemo{target: f.target, x: left + 5, y: padY, at: time.Now(), structureGen: m.content.structureGen, valid: true}
	wasExpanded := m.toggleExpanded(f.target)
	m = updateModel(t, m, mouseClickMsg{x: left + 5, y: padY})
	next, cmd = m.Update(mouseReleaseMsg{x: left + 5, y: padY})
	m = next.(*Model)
	if cmd != nil || m.toggleExpanded(f.target) != wasExpanded {
		t.Fatal("pad click toggled through memo")
	}
}
