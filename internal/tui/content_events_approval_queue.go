package tui

// clearApprovalStateExcept resets approval state on tool call and tool call
// group segments, and drops unresolved approval pills, except for the pending
// requests whose identities are listed in preserve. A top-level terminal reset
// passes every request the coordinator still has registered, so live async
// child approvals keep their control and unregistered ones do not survive.
// Resolved pills keep their outcome line.
func (b *contentBuffer) clearApprovalStateExcept(preserve map[string]struct{}) {
	b.gen++
	for i := range b.segments {
		seg := &b.segments[i]
		switch seg.kind {
		case segmentApprovalPill:
			clearApprovalPill(seg, preserve)
		case segmentToolCall:
			clearToolCallApproval(seg, preserve)
		case segmentToolCallGroup:
			clearToolGroupApproval(seg, preserve)
		}
	}
}

// approvalIdentityPreserved reports whether the pending request identity is
// still registered and must keep its control.
func approvalIdentityPreserved(preserve map[string]struct{}, identity string) bool {
	if identity == "" {
		return false
	}
	_, ok := preserve[identity]
	return ok
}

func clearApprovalPill(seg *contentSegment, preserve map[string]struct{}) {
	if seg.approvalData == nil || seg.approvalData.resolved || seg.approvalData.cleared {
		return
	}
	if approvalIdentityPreserved(preserve, seg.approvalData.identity) {
		return
	}
	seg.approvalData.cleared = true
	seg.renderDirty = true
}

func clearToolCallApproval(seg *contentSegment, preserve map[string]struct{}) {
	if seg.toolData == nil {
		return
	}
	if approvalIdentityPreserved(preserve, seg.toolData.identity) {
		return
	}
	seg.toolData.approvalPending = false
	seg.toolData.approvalResolved = false
	seg.renderDirty = true
}

func clearToolGroupApproval(seg *contentSegment, preserve map[string]struct{}) {
	if seg.toolGroupData == nil {
		return
	}
	for _, entry := range seg.toolGroupData.entries {
		if entry == nil {
			continue
		}
		if approvalIdentityPreserved(preserve, entry.identity) {
			continue
		}
		entry.approvalPending = false
		entry.approvalResolved = false
	}
	seg.renderDirty = true
}

// queuedApproval pairs a pending approval's identity with its depth field so
// the FIFO head can be found by identity rather than transcript position.
type queuedApproval struct {
	identity string
	depth    *int
}

// recomputeApprovalQueueDepths sets depth to the number of unresolved approval
// requests queued behind each request. Only the coordinator's FIFO head receives
// a suffix; without a coordinator the first pending segment does.
func (b *contentBuffer) recomputeApprovalQueueDepths() {
	var queued []queuedApproval
	for i := range b.segments {
		seg := &b.segments[i]
		switch seg.kind {
		case segmentApprovalPill:
			if seg.approvalData != nil {
				seg.approvalData.queueDepth = 0
				if !seg.approvalData.resolved && !seg.approvalData.cleared {
					queued = append(queued, queuedApproval{identity: seg.approvalData.identity, depth: &seg.approvalData.queueDepth})
				}
			}
		case segmentToolCall:
			if seg.toolData != nil {
				seg.toolData.approvalQueueDepth = 0
				if seg.toolData.approvalPending && !seg.toolData.approvalResolved {
					queued = append(queued, queuedApproval{identity: seg.toolData.identity, depth: &seg.toolData.approvalQueueDepth})
				}
			}
		case segmentToolCallGroup:
			queued = appendToolGroupApprovalQueueDepths(seg, queued)
		}
	}
	if len(queued) == 0 {
		return
	}
	head := b.approvalQueueHead(queued)
	if head < 0 {
		return
	}
	*queued[head].depth = len(queued) - 1
}

// approvalQueueHead resolves which pending approval should carry the queue
// suffix. Without a coordinator the first pending segment does. With one, only
// the segment matching the coordinator head does, so a coordinated queue whose
// head is empty (every request already decided) attaches no suffix, and an
// unknown head attaches no suffix rather than guessing from transcript order.
func (b *contentBuffer) approvalQueueHead(queued []queuedApproval) int {
	if !b.approvalCoordinated {
		return 0
	}
	for i := range queued {
		if queued[i].identity == b.approvalHead {
			return i
		}
	}
	return -1
}

func appendToolGroupApprovalQueueDepths(seg *contentSegment, queued []queuedApproval) []queuedApproval {
	if seg.toolGroupData == nil {
		return queued
	}
	for _, entry := range seg.toolGroupData.entries {
		if entry == nil {
			continue
		}
		entry.approvalQueueDepth = 0
		if entry.approvalPending && !entry.approvalResolved {
			queued = append(queued, queuedApproval{identity: entry.identity, depth: &entry.approvalQueueDepth})
		}
	}
	return queued
}
