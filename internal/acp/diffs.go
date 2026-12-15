package acp

import (
	"context"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// diffSender is the ordered update path a diff observer needs. *updateSink
// satisfies it directly so diff updates keep their order with translated
// events; tests substitute a fake.
type diffSender interface {
	emitUpdate(update sdk.SessionUpdate)
}

var _ diffSender = (*updateSink)(nil)

// diffObserverOptions configures newDiffObserver.
type diffObserverOptions struct {
	// sender receives one tool_call_update per committed mutate call. A nil
	// sender drops updates.
	sender diffSender
}

// diffObserver turns committed mutate file changes into ACP diff tool-call
// content. It implements builtin.FileChangeObserver.
type diffObserver struct {
	sender diffSender
}

var _ builtin.FileChangeObserver = (*diffObserver)(nil)

// newDiffObserver builds a builtin.FileChangeObserver that sends committed
// mutate changes as tool_call_update diff content.
func newDiffObserver(opts diffObserverOptions) *diffObserver {
	return &diffObserver{sender: opts.sender}
}

// FilesChanged sends one tool_call_update for callID carrying a diff entry per
// text change. Changes with either side binary, with no text on either side,
// or with an empty result are skipped. The sink drops updates for call ids not
// in flight; a child call's diff reaches its child session only when the sink
// has a delegation tracker. The update omits status and locations so the later
// completed update from translateToolCallFinished keeps ownership of them; the
// update sink records this diff content so that completion update resends it
// with the result text instead of replacing it.
func (o *diffObserver) FilesChanged(_ context.Context, callID string, changes []builtin.FileChange) {
	if o == nil || o.sender == nil || strings.TrimSpace(callID) == "" {
		return
	}
	content := make([]sdk.ToolCallContent, 0, len(changes))
	for _, change := range changes {
		diff, ok := fileChangeDiff(change)
		if !ok {
			continue
		}
		content = append(content, diff)
	}
	if len(content) == 0 {
		return
	}
	o.sender.emitUpdate(sdk.SessionUpdate{ToolCallUpdate: &sdk.SessionToolCallUpdate{
		SessionUpdate: "tool_call_update",
		ToolCallId:    sdk.ToolCallId(callID),
		Content:       content,
	}})
}

// trackActiveCall records a ToolCallStarted call id as in flight, with the child
// agent that owns it ("" for the parent).
func (s *updateSink) trackActiveCall(event output.Event) {
	if event.Type != output.EventTypeToolCallStarted {
		return
	}
	payload, ok := event.Payload.(output.ToolCallStartedEvent)
	if !ok || strings.TrimSpace(payload.CallID) == "" {
		return
	}
	id := sdk.ToolCallId(payload.CallID)
	agentID := strings.TrimSpace(event.Scope.AgentID)
	s.diffMu.Lock()
	defer s.diffMu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	if s.activeCalls == nil {
		s.activeCalls = make(map[sdk.ToolCallId]string)
	}
	s.activeCalls[id] = agentID
}

// releaseActiveCall forgets a ToolCallFinished call id, called by the sender
// goroutine when completion processing reaches the call.
func (s *updateSink) releaseActiveCall(event output.Event) {
	if event.Type != output.EventTypeToolCallFinished {
		return
	}
	payload, ok := event.Payload.(output.ToolCallFinishedEvent)
	if !ok || strings.TrimSpace(payload.CallID) == "" {
		return
	}
	s.diffMu.Lock()
	delete(s.activeCalls, sdk.ToolCallId(payload.CallID))
	s.diffMu.Unlock()
}

// diffOwner reports the child agent that owns the call of update and whether
// the call is in flight. Updates without diff content pass with owner "".
func (s *updateSink) diffOwner(update *sdk.SessionUpdate) (string, bool) {
	id, hasDiff := diffToolCallID(update)
	if !hasDiff {
		return "", true
	}
	if strings.TrimSpace(string(id)) == "" {
		return "", false
	}
	s.diffMu.Lock()
	defer s.diffMu.Unlock()
	agentID, ok := s.activeCalls[id]
	return agentID, ok
}

// sendQueuedUpdate sends one update the sender goroutine reached. A diff for a
// child call goes to the child session the tracker maps the call to, and is
// dropped once the tracker has no live occurrence for that child.
func (s *updateSink) sendQueuedUpdate(update sdk.SessionUpdate, agentID string) {
	id, hasDiff := diffToolCallID(&update)
	if !hasDiff {
		s.sendUpdate(update)
		return
	}
	sessionID := s.sessionID
	if agentID != "" {
		target, ok := s.delegations.diffTarget(string(id), agentID)
		if !ok {
			return
		}
		sessionID = sdk.SessionId(target)
	}
	s.trackDiffContent(sessionID, &update)
	s.sendUpdateTo(sessionID, update)
}

// diffToolCallID returns the call id of a tool_call_update carrying diff
// content, reporting false for any other update.
func diffToolCallID(update *sdk.SessionUpdate) (sdk.ToolCallId, bool) {
	if update == nil || update.ToolCallUpdate == nil {
		return "", false
	}
	for _, entry := range update.ToolCallUpdate.Content {
		if entry.Diff != nil {
			return update.ToolCallUpdate.ToolCallId, true
		}
	}
	return "", false
}

// clearDiffTracking drops every in-flight call and tracked diff entry on sink
// close.
func (s *updateSink) clearDiffTracking() {
	s.diffMu.Lock()
	s.activeCalls = nil
	s.diffContent = nil
	s.diffMu.Unlock()
}

// diffContentKey identifies tracked diff content by session and call id. A
// child's call ids are only unique within the child's session.
type diffContentKey struct {
	sessionID sdk.SessionId
	callID    sdk.ToolCallId
}

// trackDiffContent records the diff entries of a tool_call_update sent to
// sessionID, keyed by session and call id. The completed update for the same
// call resends this content because ACP replaces the tool call's Content
// collection on every update.
func (s *updateSink) trackDiffContent(sessionID sdk.SessionId, update *sdk.SessionUpdate) {
	if s == nil || update == nil || update.ToolCallUpdate == nil {
		return
	}
	id := update.ToolCallUpdate.ToolCallId
	if strings.TrimSpace(string(id)) == "" {
		return
	}
	var diffs []sdk.ToolCallContent
	for _, entry := range update.ToolCallUpdate.Content {
		if entry.Diff != nil {
			diffs = append(diffs, entry)
		}
	}
	if len(diffs) == 0 {
		return
	}
	s.diffMu.Lock()
	if s.diffContent == nil {
		s.diffContent = make(map[diffContentKey][]sdk.ToolCallContent)
	}
	s.diffContent[diffContentKey{sessionID: sessionID, callID: id}] = diffs
	s.diffMu.Unlock()
}

// attachDiffContent prepends any diff content tracked for a completed tool call
// on sessionID to its result content and forgets the tracked entry.
func (s *updateSink) attachDiffContent(sessionID sdk.SessionId, update sdk.SessionUpdate) sdk.SessionUpdate {
	toolUpdate := update.ToolCallUpdate
	if toolUpdate == nil {
		return update
	}
	id := toolUpdate.ToolCallId
	if strings.TrimSpace(string(id)) == "" {
		return update
	}
	key := diffContentKey{sessionID: sessionID, callID: id}
	s.diffMu.Lock()
	diffs := s.diffContent[key]
	delete(s.diffContent, key)
	s.diffMu.Unlock()
	if len(diffs) == 0 {
		return update
	}
	content := make([]sdk.ToolCallContent, 0, len(diffs)+len(toolUpdate.Content))
	content = append(content, diffs...)
	content = append(content, toolUpdate.Content...)
	copied := *toolUpdate
	copied.Content = content
	update.ToolCallUpdate = &copied
	return update
}

// fileChangeDiff converts one committed change into ACP diff content. Path is
// the absolute destination path for every operation, so a move diff points at
// its destination. Changes with either side binary are skipped rather than
// sent as a misleading empty diff. builtin leaves OldText and NewText empty
// when a side is absent or not valid UTF-8, so a change with no text on either
// side (such as an empty file) is skipped too.
func fileChangeDiff(change builtin.FileChange) (sdk.ToolCallContent, bool) {
	path := strings.TrimSpace(change.Path)
	if path == "" || (!change.OldExists && !change.NewExists) {
		return sdk.ToolCallContent{}, false
	}
	if change.OldBinary || change.NewBinary {
		return sdk.ToolCallContent{}, false
	}
	newText := change.NewText
	if !change.NewExists {
		newText = ""
	}
	if change.OldText == "" && newText == "" {
		return sdk.ToolCallContent{}, false
	}
	if change.OldExists {
		return sdk.ToolDiffContent(path, newText, change.OldText), true
	}
	return sdk.ToolDiffContent(path, newText), true
}
