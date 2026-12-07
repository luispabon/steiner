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
		idx := m.content.toolCallGroupEntryAtRow(seg.toolGroupData, row, m.contentRenderWidth())
		if idx < 0 || idx >= len(seg.toolGroupData.entries) {
			return toggleTarget{}, false
		}
		return toolToggleTarget(seg.toolGroupData.entries[idx])
	case segmentDelegation:
		if m.delegationRowInSegment(seg.delegData, row) < 0 {
			return toggleTarget{}, false
		}
		return delegationToggleTarget(seg.delegData, m.delegationRowInSegment(seg.delegData, row))
	case segmentDelegationGroup:
		idx, entryRow := m.content.delegationGroupEntryAtRow(seg.delegGroupData, row, m.contentRenderWidth())
		if idx < 0 || idx >= len(seg.delegGroupData.entries) {
			return toggleTarget{}, false
		}
		action := m.delegationRowAction(seg.delegGroupData.entries[idx], entryRow)
		if action < 0 {
			return toggleTarget{}, false
		}
		return delegationToggleTarget(seg.delegGroupData.entries[idx], action)
	case segmentThinkingBlock:
		if seg.thinkData != nil {
			return toggleTarget{kind: toggleThinking, thinking: seg.thinkData}, true
		}
	case segmentCompactionBanner:
		if seg.compactionData != nil {
			return toggleTarget{kind: toggleCompaction, compaction: seg.compactionData}, true
		}
	}
	return toggleTarget{}, false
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
		switch t.kind {
		case toggleTool:
			if seg.toolData == t.tool && t.tool != nil && !t.tool.approvalPending || seg.kind == segmentToolCallGroup {
				if seg.toolData == t.tool && t.tool != nil && !(t.tool.approvalPending && !t.tool.approvalResolved) {
					return i, 0, true
				}
				if seg.toolGroupData != nil {
					for idx, entry := range seg.toolGroupData.entries {
						if entry == t.tool && !(entry.approvalPending && !entry.approvalResolved) {
							row, ok := m.content.toolCallGroupEntryTopRow(seg.toolGroupData, idx, m.contentRenderWidth())
							return i, row, ok
						}
					}
				}
			}
		case toggleDelegation:
			if seg.delegData == t.delegation && t.delegation != nil {
				return i, 0, true
			}
			if seg.delegGroupData != nil {
				row := 1
				for idx, entry := range seg.delegGroupData.entries {
					if entry == t.delegation {
						return i, row, true
					}
					row += len(m.content.delegationContentRows(entry, m.contentRenderWidth())) + 1
					_ = idx
				}
			}
		case toggleThinking:
			if seg.thinkData == t.thinking && t.thinking != nil {
				return i, 0, true
			}
		case toggleCompaction:
			if seg.compactionData == t.compaction && t.compaction != nil {
				return i, 0, true
			}
		}
	}
	return 0, 0, false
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
	segIndex, _, ok := m.locateToggleTarget(t)
	if !ok {
		return false
	}
	m.applyToggle(t, segIndex)
	m.syncViewport()
	m.lastToggle = toggleMemo{target: t, x: x, y: y, at: time.Now(), structureGen: m.content.structureGen, valid: true}
	return true
}

func (m *Model) toggleTargetEligible(t toggleTarget) bool {
	if t.kind == toggleTool {
		return t.tool != nil && !(t.tool.approvalPending && !t.tool.approvalResolved)
	}
	if t.kind == toggleDelegation && t.action == toggleActionPrompt {
		return t.delegation != nil && !t.delegation.collapsed && strings.TrimSpace(t.delegation.promptText) != ""
	}
	return true
}
