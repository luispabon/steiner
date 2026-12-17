package tui

import (
	"fmt"

	"github.com/luispabon/steiner/internal/output"
)

// applyApprovalEvent opens the approval prompt for a requested tool call and
// clears it when the request is accepted or denied. With an approval
// coordinator only the FIFO head prompts, and a decision for any other request
// leaves a still-pending head in place. The tray identity is the request ID
// carried by the event, so a decision can only resolve the request that
// produced it.
func (m *Model) applyApprovalEvent(event output.Event, payload output.ApprovalEvent) {
	identity := payload.RequestID
	// An event without a request ID cannot be tied to a coordinator
	// registration, so it never prompts, clears the tray, or promotes.
	if identity == "" {
		return
	}
	switch event.Type {
	case output.EventTypeApprovalRequested:
		// Content retains every request. The tray only prompts the FIFO head,
		// so cached grants that never registered stay silent.
		if !m.approval.active && m.approvalRequestPromptable(identity) {
			m.approval = approvalState{
				active: true,
				tool:   payload.Tool,
				approvalRequest: approvalRequest{
					identity:        identity,
					mode:            payload.Mode,
					preview:         payload.Preview,
					kind:            payload.Kind,
					server:          payload.Server,
					mcpToolName:     payload.ToolName,
					noPersist:       payload.NoPersist,
					deniedPaths:     payload.DeniedPaths,
					deniedPathCount: payload.DeniedPathCount,
				},
				selectedAction: 0,
			}
			m.status.mode = "approval"
			m.activity = m.activity.static("approval required", approvalDetail(payload))
			m.input.Reset()
			m.input.Blur()
			m.syncApprovalSelection(m.approval.selectedAction)
			m.notifyBlocking(fmt.Sprintf("Tool approval required: %s", payload.Tool))
		}
	case output.EventTypeApprovalAccepted, output.EventTypeApprovalDenied:
		// The decision can be the first event carrying the outside paths, so
		// they land on the card before any early return.
		applyApprovalDecisionPaths(&m.content, identity, payload.DeniedPaths, payload.DeniedPathCount)
		if m.decisionPreservesActiveApproval(identity) {
			return
		}
		m.approval = approvalState{}
		if !m.promoteNextApproval(promoteApprovalOptions{fallbackIdentity: identity}) {
			m.status.mode = "running"
			m.input.Focus()
		}
		m.activity = m.activity.static(approvalResultLabel(event.Type), approvalDetail(payload))
	}
}

// approvalCoordinatorView is the controller surface that keeps the tray and the
// terminal reset aligned with the coordinator's FIFO queue. A controller that
// does not implement it leaves the event stream in charge of the tray.
type approvalCoordinatorView interface {
	ApprovalHeadIdentity() string
	ApprovalSnapshot() (head string, identities []string)
}

// approvalHead returns the coordinator's FIFO head identity and reports whether
// the controller coordinates approvals at all.
func (m *Model) approvalHead() (head string, coordinated bool) {
	coordinator, ok := m.controller.(approvalCoordinatorView)
	if !ok {
		return "", false
	}
	return coordinator.ApprovalHeadIdentity(), true
}

// syncApprovalHead publishes the coordinator view to the content buffer before
// an event is appended. Without a coordinator the buffer falls back to the
// first pending segment; with one, only the reported head carries the queue
// suffix, and an empty head carries it nowhere.
func (m *Model) syncApprovalHead() {
	head, coordinated := m.approvalHead()
	m.content.approvalHead = head
	m.content.approvalCoordinated = coordinated
}

// approvalSnapshot returns the coordinator's FIFO head and the identities it
// still has registered, reporting false when the controller does not coordinate
// approvals. A terminal reset preserves exactly that registered set, so no live
// request loses its control and no unregistered control survives. Head and
// identities come from one coordinator snapshot, so a concurrent Finish cannot
// leave the head outside the preserved set.
func (m *Model) approvalSnapshot() (head string, preserve map[string]struct{}, coordinated bool) {
	coordinator, ok := m.controller.(approvalCoordinatorView)
	if !ok {
		return "", nil, false
	}
	head, registered := coordinator.ApprovalSnapshot()
	preserve = make(map[string]struct{}, len(registered))
	for _, identity := range registered {
		if identity != "" {
			preserve[identity] = struct{}{}
		}
	}
	return head, preserve, true
}

// approvalRequestPromptable reports whether a requested approval should open the
// tray and notify. Without a coordinator the event stream drives the tray; with
// one, only a non-empty identity matching the FIFO head prompts, because cached
// grants emit request events without registering.
func (m *Model) approvalRequestPromptable(identity string) bool {
	// An empty request ID can never be matched to a submission, so it never
	// prompts, with or without a coordinator.
	if identity == "" {
		return false
	}
	head, coordinated := m.approvalHead()
	if !coordinated {
		return true
	}
	return identity == head
}

// decisionPreservesActiveApproval reports whether a decision for identity
// resolves a different request while the coordinator still heads the active
// approval, so the active tray and its selection must stay in place.
func (m *Model) decisionPreservesActiveApproval(identity string) bool {
	if !m.approval.active || m.approval.identity == "" || m.approval.identity == identity {
		return false
	}
	head, coordinated := m.approvalHead()
	return coordinated && head == m.approval.identity
}

type promoteApprovalOptions struct {
	fallbackIdentity string
}

// activateApproval installs a promoted request as the active tray approval
// with the status, blur, and selection sync every promotion branch shared.
func (m *Model) activateApproval(req approvalRequest, tool string, selectedAction int) {
	m.approval = approvalState{
		active:          true,
		tool:            tool,
		approvalRequest: req,
		selectedAction:  selectedAction,
	}
	m.status.mode = "approval"
	m.input.Blur()
	m.syncApprovalSelection(m.approval.selectedAction)
}

func (m *Model) promoteNextApproval(opts promoteApprovalOptions) bool {
	identity, coordinated := m.approvalHead()
	if identity == "" {
		// A coordinator with no unclaimed request has nothing to promote.
		// Falling back to transcript order could re-prompt a request that was
		// already decided.
		if coordinated {
			return false
		}
		identity = opts.fallbackIdentity
	}
	req, tool, ok := m.pendingApprovalRequest(identity)
	if !ok {
		return false
	}
	m.activateApproval(req, tool, 0)
	return true
}

// pendingApprovalRequest returns the first unresolved approval request in
// transcript order matching identity, or any request when identity is empty.
func (m *Model) pendingApprovalRequest(identity string) (approvalRequest, string, bool) {
	for i := range m.content.segments {
		if req, tool, ok := pendingApprovalInSegment(&m.content.segments[i], identity); ok {
			return req, tool, true
		}
	}
	return approvalRequest{}, "", false
}

// pendingApprovalInSegment returns the unresolved approval request a single
// segment carries for identity.
func pendingApprovalInSegment(seg *contentSegment, identity string) (approvalRequest, string, bool) {
	switch seg.kind {
	case segmentToolCall:
		if tc := seg.toolData; pendingToolCallMatches(tc, identity) {
			return tc.approvalRequest, tc.tool, true
		}
	case segmentToolCallGroup:
		if seg.toolGroupData == nil {
			return approvalRequest{}, "", false
		}
		for _, tc := range seg.toolGroupData.entries {
			if pendingToolCallMatches(tc, identity) {
				return tc.approvalRequest, tc.tool, true
			}
		}
	case segmentApprovalPill:
		if ad := seg.approvalData; pendingApprovalPillMatches(ad, identity) {
			return ad.approvalRequest, ad.tool, true
		}
	}
	return approvalRequest{}, "", false
}

// pendingToolCallMatches reports whether a tool call carries an unresolved
// approval request for identity.
func pendingToolCallMatches(tc *toolCallSegment, identity string) bool {
	return tc != nil && tc.approvalPending && !tc.approvalResolved && (identity == "" || tc.identity == identity)
}

// pendingApprovalPillMatches reports whether an approval pill is still pending
// for identity.
func pendingApprovalPillMatches(ad *approvalPillData, identity string) bool {
	return ad != nil && !ad.resolved && !ad.cleared && (identity == "" || ad.identity == identity)
}

// applyApprovalDecisionPaths copies the outside paths a decision event carries
// onto the tool-call control that raised the request, so an embedded card keeps
// them when the decision is the first event to report them. A decision without
// paths leaves what the request recorded in place.
func applyApprovalDecisionPaths(buffer *contentBuffer, identity string, paths []string, count int) {
	if len(paths) == 0 && count <= 0 {
		return
	}
	changed := false
	for i := range buffer.segments {
		seg := &buffer.segments[i]
		switch seg.kind {
		case segmentToolCall:
			if seg.toolData != nil && seg.toolData.identity == identity {
				seg.toolData.deniedPaths = paths
				seg.toolData.deniedPathCount = count
				seg.renderDirty = true
				changed = true
			}
		case segmentToolCallGroup:
			if seg.toolGroupData == nil {
				continue
			}
			for _, entry := range seg.toolGroupData.entries {
				if entry == nil || entry.identity != identity {
					continue
				}
				entry.deniedPaths = paths
				entry.deniedPathCount = count
				seg.renderDirty = true
				changed = true
			}
		}
	}
	if changed {
		buffer.gen++
	}
}
