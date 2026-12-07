package tui

import (
	"strings"
	"time"
)

type toggleKind int

const (
	toggleTool toggleKind = iota
	toggleDelegation
	toggleThinking
	toggleCompaction
)

type toggleAction int

const (
	toggleActionBox toggleAction = iota
	toggleActionPrompt
)

type toggleTarget struct {
	kind       toggleKind
	action     toggleAction
	tool       *toolCallSegment
	delegation *delegationDisplayState
	thinking   *thinkingBlockData
	compaction *compactionBannerData
}

type toggleMemo struct {
	target       toggleTarget
	x, y         int
	at           time.Time
	structureGen uint64
	valid        bool
}

func (m *Model) toggleTargetAt(contentLine int) (toggleTarget, bool) {
	segIndex, row, ok := m.content.segmentAtContentLine(contentLine)
	if !ok {
		return toggleTarget{}, false
	}
	seg := &m.content.segments[segIndex]
	switch seg.kind {
	case segmentToolCall:
		return toolToggleTarget(seg.toolData)
	case segmentToolCallGroup:
		return m.toolGroupToggleTarget(seg, row)
	case segmentDelegation:
		return m.delegationSegmentToggleTarget(seg, row)
	case segmentDelegationGroup:
		return m.delegationGroupToggleTarget(seg, row)
	case segmentThinkingBlock:
		return thinkingToggleTarget(seg.thinkData)
	case segmentCompactionBanner:
		return compactionToggleTarget(seg.compactionData)
	}
	return toggleTarget{}, false
}

func (m *Model) toolGroupToggleTarget(seg *contentSegment, row int) (toggleTarget, bool) {
	if seg.toolGroupData == nil {
		return toggleTarget{}, false
	}
	idx := m.content.toolCallGroupEntryAtRow(seg.toolGroupData, row, m.contentRenderWidth())
	if idx < 0 || idx >= len(seg.toolGroupData.entries) {
		return toggleTarget{}, false
	}
	return toolToggleTarget(seg.toolGroupData.entries[idx])
}

func (m *Model) delegationSegmentToggleTarget(seg *contentSegment, row int) (toggleTarget, bool) {
	action := m.delegationRowInSegment(seg.delegData, row)
	if action < 0 {
		return toggleTarget{}, false
	}
	return delegationToggleTarget(seg.delegData, action)
}

func (m *Model) delegationGroupToggleTarget(seg *contentSegment, row int) (toggleTarget, bool) {
	if seg.delegGroupData == nil {
		return toggleTarget{}, false
	}
	idx, entryRow := m.content.delegationGroupEntryAtRow(seg.delegGroupData, row, m.contentRenderWidth())
	if idx < 0 || idx >= len(seg.delegGroupData.entries) {
		return toggleTarget{}, false
	}
	action := m.delegationRowAction(seg.delegGroupData.entries[idx], entryRow)
	if action < 0 {
		return toggleTarget{}, false
	}
	return delegationToggleTarget(seg.delegGroupData.entries[idx], action)
}

func thinkingToggleTarget(data *thinkingBlockData) (toggleTarget, bool) {
	if data == nil {
		return toggleTarget{}, false
	}
	return toggleTarget{kind: toggleThinking, thinking: data}, true
}

func compactionToggleTarget(data *compactionBannerData) (toggleTarget, bool) {
	if data == nil {
		return toggleTarget{}, false
	}
	return toggleTarget{kind: toggleCompaction, compaction: data}, true
}

func toolToggleTarget(tc *toolCallSegment) (toggleTarget, bool) {
	if tc == nil || (tc.approvalPending && !tc.approvalResolved) {
		return toggleTarget{}, false
	}
	return toggleTarget{kind: toggleTool, tool: tc}, true
}

func delegationToggleTarget(dd *delegationDisplayState, action int) (toggleTarget, bool) {
	if dd == nil {
		return toggleTarget{}, false
	}
	t := toggleTarget{kind: toggleDelegation, delegation: dd}
	if action == 1 {
		if dd.collapsed || strings.TrimSpace(dd.promptText) == "" {
			return toggleTarget{}, false
		}
		t.action = toggleActionPrompt
	}
	return t, true
}

func (m *Model) locateToggleTarget(t toggleTarget) (int, int, bool) {
	for i := range m.content.segments {
		if m.content.isSegmentHidden(i) {
			continue
		}
		seg := &m.content.segments[i]
		var row int
		var ok bool
		switch t.kind {
		case toggleTool:
			row, ok = m.locateToolTarget(seg, t.tool)
		case toggleDelegation:
			row, ok = m.locateDelegationTarget(seg, t.delegation)
		case toggleThinking:
			ok = seg.thinkData != nil && seg.thinkData == t.thinking
		case toggleCompaction:
			ok = seg.compactionData != nil && seg.compactionData == t.compaction
		}
		if ok {
			return i, row, true
		}
	}
	return 0, 0, false
}

func (m *Model) locateToolTarget(seg *contentSegment, target *toolCallSegment) (int, bool) {
	if target == nil {
		return 0, false
	}
	if target.approvalPending && !target.approvalResolved {
		return 0, false
	}
	if seg.kind == segmentToolCall && seg.toolData == target {
		return 0, true
	}
	if seg.kind != segmentToolCallGroup || seg.toolGroupData == nil {
		return 0, false
	}
	for idx, entry := range seg.toolGroupData.entries {
		if entry == target {
			row, ok := m.content.toolCallGroupEntryTopRow(seg.toolGroupData, idx, m.contentRenderWidth())
			return row, ok
		}
	}
	return 0, false
}

func (m *Model) locateDelegationTarget(seg *contentSegment, target *delegationDisplayState) (int, bool) {
	if target == nil {
		return 0, false
	}
	if seg.kind == segmentDelegation && seg.delegData == target {
		return 0, true
	}
	if seg.kind != segmentDelegationGroup || seg.delegGroupData == nil {
		return 0, false
	}
	for idx, entry := range seg.delegGroupData.entries {
		if entry == target {
			row, ok := m.content.delegationGroupEntryFirstRow(seg.delegGroupData, idx, m.contentRenderWidth())
			if ok && idx > 0 {
				row--
			}
			return row, ok
		}
	}
	return 0, false
}

func (m *Model) toggleExpanded(t toggleTarget) bool {
	switch t.kind {
	case toggleTool:
		return t.tool != nil && !t.tool.collapsed
	case toggleDelegation:
		if t.delegation == nil {
			return false
		}
		if t.action == toggleActionPrompt {
			return !t.delegation.promptCollapsed
		}
		return !t.delegation.collapsed
	case toggleThinking:
		return t.thinking != nil && !t.thinking.collapsed
	case toggleCompaction:
		return t.compaction != nil && t.compaction.expanded
	}
	return false
}

func (m *Model) applyToggle(t toggleTarget, segIndex int) {
	switch t.kind {
	case toggleTool:
		t.tool.collapsed = !t.tool.collapsed
	case toggleDelegation:
		if t.action == toggleActionPrompt {
			t.delegation.promptCollapsed = !t.delegation.promptCollapsed
		} else {
			t.delegation.collapsed = !t.delegation.collapsed
		}
	case toggleThinking:
		t.thinking.collapsed = !t.thinking.collapsed
	case toggleCompaction:
		t.compaction.expanded = !t.compaction.expanded
	}
	m.content.segments[segIndex].renderDirty = true
	m.content.gen++
}

func (m *Model) performToggle(t toggleTarget, x, y int) bool {
	segIndex, row, ok := m.locateToggleTarget(t)
	if !ok {
		return false
	}
	collapsing := m.toggleExpanded(t)
	switch {
	case m.autoScroll:
		// Following keeps the bottom anchored for both toggle directions; a pin leaves a gap idle sessions never fill.
		m.pin = viewPin{}
		m.applyToggle(t, segIndex)
	case collapsing:
		first, found := m.content.contentLineForSegmentRow(segIndex, row)
		if found {
			// A toggle only changes rows at or after this row, so its line stays fixed while collapsing.
			top := m.viewport.YOffset() - m.contentTopPad
			off := max(0, first-top)
			m.applyToggle(t, segIndex)
			m.pin = viewPin{active: true, target: t, off: off, structureGen: m.content.structureGen}
		} else {
			m.applyToggle(t, segIndex)
		}
	default:
		m.applyToggle(t, segIndex)
	}
	m.syncViewport()
	m.lastToggle = toggleMemo{target: t, x: x, y: y, at: time.Now(), structureGen: m.content.structureGen, valid: true}
	return true
}

func (m *Model) toggleTargetEligible(t toggleTarget) bool {
	if t.kind == toggleTool {
		return t.tool != nil && (!t.tool.approvalPending || t.tool.approvalResolved)
	}
	if t.kind == toggleDelegation && t.action == toggleActionPrompt {
		return t.delegation != nil && !t.delegation.collapsed && strings.TrimSpace(t.delegation.promptText) != ""
	}
	return true
}
