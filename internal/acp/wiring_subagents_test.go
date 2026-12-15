package acp

import (
	"context"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/session"
)

// wiringChildAgentID is the agent id startChildDelegation gives its child.
const wiringChildAgentID = "child-1"

// wiringInvalidRequestCode is the code a child session refuses requests with.
// Unknown session ids keep -32002.
const wiringInvalidRequestCode = -32600

// subagentFixture is a session that has prompted once, so its protocol and
// host exist, plus a scripted delegation that announces child-1.
type subagentFixture struct {
	root      string
	sdkClient *sdk.ClientSideConnection
	conn      *connection
	client    *wiringClient
	proto     *sessionProtocol
	rec       *wiringRecordingActions
	sessionID sdk.SessionId
	childID   sdk.SessionId
}

// startSubagentsConnection starts a connection whose client advertises the
// subagents capability when subagents is true.
func startSubagentsConnection(t *testing.T, opts ServerOptions, client sdk.Client, subagents bool) (*sdk.ClientSideConnection, *connection) {
	t.Helper()
	sdkClient, conn, _, _ := startLifecyclePipe(t, opts, client)
	req := sdk.InitializeRequest{ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion)}
	if subagents {
		req.ClientCapabilities = sdk.ClientCapabilities{Subagents: &sdk.SubagentCapabilities{}}
	}
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, err := sdkClient.Initialize(ctx, req); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
	return sdkClient, conn
}

func newSubagentFixture(t *testing.T, subagents bool) subagentFixture {
	t.Helper()
	root := raceSingleRoot(t)
	client := newWiringClient()
	lives := make(chan *wiringLive, 1)
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions { return wiringLiveOptions{} })
	opts := ServerOptions{Factory: factory, Store: store, LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil)}
	sdkClient, conn := startSubagentsConnection(t, opts, client, subagents)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sess, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if _, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
		SessionId: sess.SessionId,
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("hello")},
	}); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	live := awaitPromptValue(t, lives, "live build")
	proto := raceLookupProtocol(t, conn, sess.SessionId)
	rec := wiringInstallRecorder(proto, live.live)
	startChildDelegation(proto.sink)
	if err := proto.sink.flush(ctx); err != nil {
		t.Fatalf("flush() error = %v", err)
	}
	return subagentFixture{
		root:      root,
		sdkClient: sdkClient,
		conn:      conn,
		client:    client,
		proto:     proto,
		rec:       rec,
		sessionID: sess.SessionId,
		childID:   sdk.SessionId(string(sess.SessionId) + ":" + wiringChildAgentID),
	}
}

func TestChildSessionRejectsSessionRequests(t *testing.T) {
	f := newSubagentFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	child := f.childID
	cases := []struct {
		name string
		call func() error
	}{
		{"prompt", func() error {
			_, err := f.sdkClient.Prompt(ctx, sdk.PromptRequest{SessionId: child, Prompt: []sdk.ContentBlock{sdk.TextBlock("hi")}})
			return err
		}},
		{"close", func() error {
			_, err := f.sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: child})
			return err
		}},
		{"title", func() error {
			_, err := f.sdkClient.SetSessionTitle(ctx, sdk.SetSessionTitleRequest{SessionId: child, Title: "renamed"})
			return err
		}},
		{"mode", func() error {
			_, err := f.sdkClient.SetSessionMode(ctx, sdk.SetSessionModeRequest{SessionId: child, ModeId: sdk.SessionModeId(config.ExecutionModePlan)})
			return err
		}},
		{"config option", func() error {
			_, err := f.sdkClient.SetSessionConfigOption(ctx, sdk.SetSessionConfigOptionRequest{ValueId: &sdk.SetSessionConfigOptionValueId{
				SessionId: child,
				ConfigId:  configOptionMode,
				Value:     "plan",
			}})
			return err
		}},
		{"load", func() error {
			_, err := f.sdkClient.LoadSession(ctx, sdk.LoadSessionRequest{SessionId: child, Cwd: f.root, McpServers: []sdk.McpServer{}})
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			requireChildSessionError(t, tc.name, tc.call(), child, f.sessionID)
		})
	}
}

func TestChildSessionCancelDispatchesDelegateCancel(t *testing.T) {
	f := newSubagentFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := f.sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: f.childID}); err != nil {
		t.Fatalf("Cancel(child) error = %v", err)
	}
	f.rec.waitForAction(t, "CancelDelegate", func(action interactive.Action) bool {
		cancelDelegate, ok := action.(interactive.CancelDelegate)
		return ok && cancelDelegate.AgentID == wiringChildAgentID
	})
}

func TestUnknownChildSessionCancelIsNoop(t *testing.T) {
	f := newSubagentFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	other, err := f.sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: f.root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	ids := []sdk.SessionId{
		sdk.SessionId(string(f.sessionID) + ":missing-1"),
		sdk.SessionId("missing-session:" + wiringChildAgentID),
		// The other session has no prompt protocol, so it owns no child.
		sdk.SessionId(string(other.SessionId) + ":" + wiringChildAgentID),
	}
	for _, id := range ids {
		if cancelErr := f.conn.Cancel(ctx, sdk.CancelNotification{SessionId: id}); cancelErr != nil {
			t.Errorf("Cancel(%q) error = %v, want nil", id, cancelErr)
		}
	}
	for _, action := range f.rec.snapshot() {
		if _, ok := action.(interactive.CancelDelegate); ok {
			t.Errorf("unknown child cancel dispatched %+v", action)
		}
	}
}

func TestScopedApprovalRoutesToChildSession(t *testing.T) {
	cases := []struct {
		name      string
		subagents bool
		wantChild bool
	}{
		{name: "subagents capability targets child session", subagents: true, wantChild: true},
		{name: "without subagents capability targets parent session", subagents: false, wantChild: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSubagentFixture(t, tc.subagents)
			f.client.setPermission(permissionTestReplySelected("allow_once"))
			f.proto.sink.Emit(permissionTestEvent(wiringChildAgentID, permissionTestParams("req-child", "child-call")))
			requests := f.client.waitPermissionRequests(t, 1)
			wantSession := f.sessionID
			if tc.wantChild {
				wantSession = f.childID
			}
			if requests[0].SessionId != wantSession {
				t.Errorf("child approval session = %q, want %q", requests[0].SessionId, wantSession)
			}
			f.rec.waitForAction(t, "child SubmitApproval", wiringSubmitApproval("req-child"))

			f.proto.sink.Emit(permissionTestEvent("", permissionTestParams("req-parent", "call-1")))
			requests = f.client.waitPermissionRequests(t, 2)
			if requests[1].SessionId != f.sessionID {
				t.Errorf("parent approval session = %q, want %q", requests[1].SessionId, f.sessionID)
			}
			f.rec.waitForAction(t, "parent SubmitApproval", wiringSubmitApproval("req-parent"))
		})
	}
}

func TestChildDelegationUpdatesRouteToChildSession(t *testing.T) {
	f := newSubagentFixture(t, true)
	f.client.waitNotification(t, "running subagent update for the child", func(n sdk.SessionNotification) bool {
		su := n.Update.SubagentUpdate
		return n.SessionId == f.sessionID && su != nil && su.SessionId == f.childID && su.State != nil && su.State.Running != nil
	})
	f.client.waitNotification(t, "child tool call", func(n sdk.SessionNotification) bool {
		return n.SessionId == f.childID && wiringToolCallID(n) == "child-call"
	})
	f.client.mu.Lock()
	defer f.client.mu.Unlock()
	for _, n := range f.client.updates {
		if n.SessionId == f.sessionID && wiringToolCallID(n) == "child-call" {
			t.Errorf("child tool call reached parent session: %+v", n.Update)
		}
	}
}

// wiringLastParentUpdate returns the last tool_call_update for callID that the
// client received on sessionID.
func wiringLastParentUpdate(t *testing.T, client *wiringClient, sessionID sdk.SessionId, callID sdk.ToolCallId) sdk.SessionUpdate {
	t.Helper()
	client.mu.Lock()
	defer client.mu.Unlock()
	for i := len(client.updates) - 1; i >= 0; i-- {
		n := client.updates[i]
		if n.SessionId == sessionID && n.Update.ToolCallUpdate != nil && n.Update.ToolCallUpdate.ToolCallId == callID {
			return n.Update
		}
	}
	t.Fatalf("no tool_call_update for %s on session %s", callID, sessionID)
	return sdk.SessionUpdate{}
}

// TestSubagentCloseSettlesOutstandingDelegation checks that closing the parent
// session fails its still-running delegation call before the close returns. The
// child is not cancelled.
func TestSubagentCloseSettlesOutstandingDelegation(t *testing.T) {
	f := newSubagentFixture(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, err := f.sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: f.sessionID}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	f.client.waitNotification(t, "failed parent call on session close", func(n sdk.SessionNotification) bool {
		u := n.Update.ToolCallUpdate
		return n.SessionId == f.sessionID && u != nil && u.ToolCallId == "call-1" && u.Status != nil && *u.Status == sdk.ToolCallStatusFailed
	})
	update := wiringLastParentUpdate(t, f.client, f.sessionID, "call-1")
	if got := toolUpdateText(t, update); got != sessionClosedDelegationSummary {
		t.Errorf("close summary = %q, want %q", got, sessionClosedDelegationSummary)
	}
}

// TestSubagentLateSettleAfterPromptStopIsDelivered checks that a child result
// arriving after the prompt already stopped still completes the parent call.
func TestSubagentLateSettleAfterPromptStopIsDelivered(t *testing.T) {
	f := newSubagentFixture(t, true)
	f.proto.sink.Emit(testComplete(wiringChildAgentID, "complete", 1000, "late result"))
	f.client.waitNotification(t, "completed parent call after the prompt stopped", func(n sdk.SessionNotification) bool {
		u := n.Update.ToolCallUpdate
		return n.SessionId == f.sessionID && u != nil && u.ToolCallId == "call-1" && u.Status != nil && *u.Status == sdk.ToolCallStatusCompleted
	})
	update := wiringLastParentUpdate(t, f.client, f.sessionID, "call-1")
	if got := toolUpdateText(t, update); got != "completed in 1s\n\nlate result" {
		t.Errorf("late summary = %q, want the child result", got)
	}
}

// wiringSubmitApproval matches the allow-once decision for one approval request.
func wiringSubmitApproval(requestID string) func(interactive.Action) bool {
	return func(action interactive.Action) bool {
		submit, ok := action.(interactive.SubmitApproval)
		return ok && submit.Identity == requestID && submit.Decision == permissionDecisionAllowOnce
	}
}

// requireChildSessionError checks a -32600 refusal whose data names the child
// and its parent session.
func requireChildSessionError(t *testing.T, name string, err error, childID, parentID sdk.SessionId) {
	t.Helper()
	reqErr := protocolRequestError(t, name, err, wiringInvalidRequestCode)
	data, ok := reqErr.Data.(map[string]any)
	if !ok {
		t.Fatalf("%s error data = %T, want map[string]any", name, reqErr.Data)
	}
	if data["sessionId"] != string(childID) {
		t.Errorf("%s error data.sessionId = %v, want %q", name, data["sessionId"], childID)
	}
	if data["parentSessionId"] != string(parentID) {
		t.Errorf("%s error data.parentSessionId = %v, want %q", name, data["parentSessionId"], parentID)
	}
}

// wiringToolCallID returns the tool call id a notification carries, or "".
func wiringToolCallID(n sdk.SessionNotification) sdk.ToolCallId {
	switch {
	case n.Update.ToolCall != nil:
		return n.Update.ToolCall.ToolCallId
	case n.Update.ToolCallUpdate != nil:
		return n.Update.ToolCallUpdate.ToolCallId
	}
	return ""
}

// waitNotification blocks until a session notification satisfies pred.
func (c *wiringClient) waitNotification(t *testing.T, what string, pred func(sdk.SessionNotification) bool) {
	t.Helper()
	for {
		c.mu.Lock()
		for _, n := range c.updates {
			if pred(n) {
				c.mu.Unlock()
				return
			}
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for %s", what)
			return
		}
	}
}
