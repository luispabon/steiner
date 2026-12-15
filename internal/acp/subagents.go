package acp

import (
	"strings"
	"sync"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

// subagentSessionContentType is the tool-call content discriminator that
// references a child session. Agents send it only when the client advertised
// the 'subagents' capability.
const subagentSessionContentType = "session"

// subagentUpdate is one session update tagged with the session that receives
// it: the parent session, or a child session named "<threadID>:<agentID>".
type subagentUpdate struct {
	sessionID string
	update    sdk.SessionUpdate
}

// delegationTrackerOptions configures a delegation tracker. parentSessionID
// names the session the parent delegation tool calls belong to; threadID
// prefixes child session ids and defaults to parentSessionID when empty.
// caps.subagents enables the client-side child sessions.
type delegationTrackerOptions struct {
	parentSessionID string
	threadID        string
	caps            clientCapabilities
	// onChildIdle receives the child session id when an announced child returns
	// to idle. It runs under the tracker lock, so it must not call the tracker.
	onChildIdle func(childSessionID string)
}

// delegationTracker turns delegation lifecycle and child-scoped output events
// into ACP session updates. Delegations are keyed by (BatchID, CallID) so a
// provider call id repeated across batches stays distinct, while a follow_up
// occurrence reuses its agent's child session. Without the client's subagents
// capability only the parent delegation tool call is updated and every
// child-session query reports false.
//
// The tracker is a pure state machine: the wiring feeds it events and sends the
// returned updates in order. Handle runs on the session sink goroutine; the
// query methods run on session/cancel and session/prompt handlers, so every
// method takes mu.
type delegationTracker struct {
	parentID  string
	threadID  string
	subagents bool

	// mu guards the occurrence state below. Settled occurrences are kept for
	// the session lifetime: a later delivery falls back to the newest occurrence
	// of its agent, so dropping one would bind that delivery to another call.
	mu          sync.Mutex
	occurrences map[subagentOccurrenceKey]*trackedDelegation
	// order lists occurrences in first-seen order for deterministic lookups.
	order      []*trackedDelegation
	byAgent    map[string][]*trackedDelegation
	children   map[string]*childSession
	pending    map[string]map[string]struct{}
	suppressed map[string]struct{}

	// onChildIdle is fixed at construction and called by childIdleLocked under mu.
	onChildIdle func(childSessionID string)
}

// subagentOccurrenceKey identifies one delegation occurrence. Provider call ids
// repeat across batches and follow_up reuses agent ids, so both participate.
type subagentOccurrenceKey struct {
	batchID string
	callID  string
}

func subagentKey(batchID, callID string) subagentOccurrenceKey {
	return subagentOccurrenceKey{batchID: strings.TrimSpace(batchID), callID: strings.TrimSpace(callID)}
}

// trackedDelegation is one delegation occurrence and the parent tool call's
// display state. The completion update is emitted only when the occurrence's
// ordinary tool-call finish was an async acknowledgement the tracker
// suppressed: a blocking call's tool result stays authoritative, so the tracker
// never writes a second completion over it.
type trackedDelegation struct {
	key               subagentOccurrenceKey
	agentID           string
	attached          bool
	finishSuppressed  bool
	settled           bool
	completionEmitted bool
	failed            bool
	summary           string
	userCancelled     bool
}

// childSession is one child session announced through a subagent_update on the
// parent. The child session id is the identity later child traffic and client
// requests carry.
type childSession struct {
	parentID  string
	agentID   string
	childID   string
	announced bool
}

// newDelegationTracker builds a tracker for one ACP session.
func newDelegationTracker(opts delegationTrackerOptions) *delegationTracker {
	parentID := strings.TrimSpace(opts.parentSessionID)
	threadID := strings.TrimSpace(opts.threadID)
	if threadID == "" {
		threadID = parentID
	}
	return &delegationTracker{
		parentID:    parentID,
		threadID:    threadID,
		subagents:   opts.caps.subagents,
		occurrences: make(map[subagentOccurrenceKey]*trackedDelegation),
		byAgent:     make(map[string][]*trackedDelegation),
		children:    make(map[string]*childSession),
		pending:     make(map[string]map[string]struct{}),
		suppressed:  make(map[string]struct{}),
		onChildIdle: opts.onChildIdle,
	}
}

// Handle maps one output event to the ordered updates it produces. It consumes
// the delegation lifecycle events, delegation tool-call finishes, sub-agent
// delivery and child-scoped transcript events; every other event returns nil.
// The delegation lifecycle events are emitted child-scoped but always settle
// the parent call, so they are handled whatever their scope. The wiring calls
// Handle on the sink goroutine for unscoped events and for the events the sink
// hands to onScopedEvent, so both keep their queue order.
func (t *delegationTracker) Handle(event output.Event) []subagentUpdate {
	if t == nil {
		return nil
	}
	switch event.Type {
	case output.EventTypeDelegationAccepted:
		return t.handleAccepted(event.Payload)
	case output.EventTypeDelegationQueued:
		return t.handleQueued(event.Payload)
	case output.EventTypeDelegationStarted:
		return t.handleStarted(event.Payload)
	case output.EventTypeDelegationComplete:
		return t.handleComplete(event.Payload)
	case output.EventTypeDelegationFailed:
		return t.handleFailed(event.Payload)
	case output.EventTypeSubAgentsDelivered:
		return t.handleDelivered(event.Payload)
	case output.EventTypeToolCallFinished:
		// A child-scoped finish is a tool call inside the child session, not a
		// parent delegation call.
		if event.Scope.AgentID == "" {
			return t.handleToolFinished(event.Payload)
		}
	}
	if event.Scope.AgentID == "" {
		return nil
	}
	return t.handleScoped(event)
}

// isChild reports whether id names a child session, returning the parent
// session id and the child's agent id.
func (t *delegationTracker) isChild(id string) (parentID, agentID string, ok bool) {
	if t == nil || !t.subagents {
		return "", "", false
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return "", "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, child := range t.children {
		if child.childID == id {
			return child.parentID, child.agentID, true
		}
	}
	return "", "", false
}

// cancelChild maps a session/cancel on a child session to the delegate cancel
// the wiring dispatches as interactive.CancelDelegate{AgentID}. It also marks the
// agent's unsettled occurrences as user-cancelled, so a failure that follows
// reports the cancelled summary. A child that completes normally keeps its own
// summary even when the cancel raced it.
func (t *delegationTracker) cancelChild(sessionID string) (interactive.CancelDelegate, bool) {
	_, agentID, ok := t.isChild(sessionID)
	if !ok {
		return interactive.CancelDelegate{}, false
	}
	t.mu.Lock()
	for _, record := range t.byAgent[agentID] {
		if !record.settled {
			record.userCancelled = true
		}
	}
	t.mu.Unlock()
	return interactive.CancelDelegate{AgentID: agentID}, true
}

// childPromptError returns the -32600 request error a session/prompt aimed at a
// child session is refused with, naming the parent session that owns the child.
// It returns nil for any other session id.
func (t *delegationTracker) childPromptError(sessionID string) error {
	parentID, _, ok := t.isChild(sessionID)
	if !ok {
		return nil
	}
	return sdk.NewInvalidRequest(map[string]any{
		"error":           "session is a child sub-agent session; prompt its parent session instead",
		"sessionId":       strings.TrimSpace(sessionID),
		"parentSessionId": parentID,
	})
}

// suppressToolFinished reports whether the translated completed update of the
// most recent ToolCallFinishedEvent for callID must be dropped. The wiring asks
// immediately after handing that event to Handle. Only an accepted async job's
// acknowledgement is suppressed: immediate failures and refusals keep their own
// update, and the parent tool call stays in_progress until its delegation event
// settles it.
func (t *delegationTracker) suppressToolFinished(callID string) bool {
	if t == nil {
		return false
	}
	callID = strings.TrimSpace(callID)
	if callID == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	_, ok := t.suppressed[callID]
	return ok
}

// diffTarget reports the child session a sub-agent mutate diff for callID
// belongs to, for the wiring that routes diffs the sink's in-flight parent call
// gate would drop. A diff is routable while an occurrence of the child is live,
// and never for the parent's own delegation call id.
func (t *delegationTracker) diffTarget(callID, agentID string) (string, bool) {
	if t == nil || !t.subagents {
		return "", false
	}
	callID = strings.TrimSpace(callID)
	agentID = strings.TrimSpace(agentID)
	if callID == "" || agentID == "" {
		return "", false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	child := t.children[agentID]
	if child == nil {
		return "", false
	}
	for _, record := range t.byAgent[agentID] {
		if record.key.callID == callID || record.settled {
			continue
		}
		return child.childID, true
	}
	return "", false
}

// childLocked returns the child session for agentID, creating the association
// on first use. The session id is stable for the agent's lifetime, so a
// follow_up reuses the same child session.
func (t *delegationTracker) childLocked(agentID string) *childSession {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return nil
	}
	if child := t.children[agentID]; child != nil {
		return child
	}
	child := &childSession{
		parentID: t.parentID,
		agentID:  agentID,
		childID:  t.threadID + ":" + agentID,
	}
	t.children[agentID] = child
	return child
}

// subagentSessionUpdate builds a subagent_update for one child, sent on the
// parent session. An empty title and nil state leave those fields unchanged.
func subagentSessionUpdate(childID, title string, state *sdk.StateUpdate) sdk.SessionUpdate {
	update := &sdk.SessionSubagentUpdate{
		SessionUpdate: "subagent_update",
		SessionId:     sdk.SessionId(childID),
		State:         state,
	}
	if trimmed := strings.TrimSpace(title); trimmed != "" {
		update.Title = sdk.Ptr(trimmed)
	}
	return sdk.SessionUpdate{SubagentUpdate: update}
}

// childSessionContent is the display-only tool-call content that references a
// child session from its parent delegation call.
func childSessionContent(childID string) []sdk.ToolCallContent {
	return []sdk.ToolCallContent{{Session: &sdk.ToolCallContentSession{
		Type:      subagentSessionContentType,
		SessionId: sdk.SessionId(childID),
	}}}
}

func runningStateUpdate() *sdk.StateUpdate {
	return &sdk.StateUpdate{Running: &sdk.StateUpdateRunning{State: "running"}}
}

func requiresActionStateUpdate() *sdk.StateUpdate {
	return &sdk.StateUpdate{RequiresAction: &sdk.StateUpdateRequiresAction{State: "requires_action"}}
}

func idleStateUpdate(failed bool) *sdk.StateUpdate {
	idle := &sdk.StateUpdateIdle{State: "idle"}
	if failed {
		idle.IdleStateUpdate.Error = &sdk.IdleStateUpdateError{StopReason: "error"}
	} else {
		idle.IdleStateUpdate.EndTurn = &sdk.IdleStateUpdateEndTurn{StopReason: "end_turn"}
	}
	return &sdk.StateUpdate{Idle: idle}
}

func tagSubagentUpdates(sessionID string, updates []sdk.SessionUpdate) []subagentUpdate {
	out := make([]subagentUpdate, 0, len(updates))
	for _, update := range updates {
		out = append(out, subagentUpdate{sessionID: sessionID, update: update})
	}
	return out
}
