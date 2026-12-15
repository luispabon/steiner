package acp

import (
	"context"
	"sync"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tool"
)

func wiringApprovalOptions() []struct {
	id   sdk.PermissionOptionId
	name string
	kind sdk.PermissionOptionKind
} {
	return []struct {
		id   sdk.PermissionOptionId
		name string
		kind sdk.PermissionOptionKind
	}{
		{id: "allow_once", name: "Allow", kind: sdk.PermissionOptionKindAllowOnce},
		{id: "allow_always", name: "Always allow for this session", kind: sdk.PermissionOptionKindAllowAlways},
		{id: "reject_once", name: "Reject", kind: sdk.PermissionOptionKindRejectOnce},
	}
}

func TestProtocolPermissionApprovalDecisions(t *testing.T) {
	cases := []struct {
		name         string
		optionID     string
		wantAllow    bool
		wantMessage  string
		wantDecision string
	}{
		{name: "allow once", optionID: "allow_once", wantAllow: true, wantMessage: "approved", wantDecision: permissionDecisionAllowOnce},
		{name: "always allow", optionID: "allow_always", wantAllow: true, wantMessage: "always allowed", wantDecision: permissionDecisionAlwaysAllow},
		{name: "deny", optionID: "reject_once", wantAllow: false, wantMessage: "denied", wantDecision: permissionDecisionDeny},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := raceSingleRoot(t)
			client := newWiringClient()
			client.setPermission(func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
				return trustSelectedResponse(tc.optionID), nil
			})
			lives := make(chan *wiringLive, 1)
			runnerStarted := make(chan struct{}, 1)
			proceed := newRaceGate()
			t.Cleanup(proceed.release)
			approvalResult := make(chan tool.ApprovalResponse, 1)
			factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
				return wiringLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
					runnerStarted <- struct{}{}
					if !proceed.wait(ctx) {
						return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
					}
					responseCh := make(chan tool.ApprovalResponse, 1)
					err := live.Approver(live.EventSink()).RequestApproval(ctx, tool.ApprovalRequest{
						Tool:     tool.ToolDef{Name: "bash"},
						Input:    map[string]any{"command": "ls"},
						CallID:   "call-1",
						Kind:     tool.ApprovalKindPath,
						Reason:   "approval required",
						Response: responseCh,
					})
					if err != nil {
						return interactive.RunResult{}, err
					}
					select {
					case resp := <-responseCh:
						approvalResult <- resp
					case <-ctx.Done():
						return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
					}
					return promptTestCompleted(in, "permission done"), nil
				}}
			})
			sdkClient, conn := wiringStartConnection(t, factory, client)
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			sess, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
			if err != nil {
				t.Fatalf("NewSession() error = %v", err)
			}
			promptCh := raceStartPrompt(ctx, sdkClient, sess.SessionId, "PERMISSIONPROMPT")
			live := awaitPromptValue(t, lives, "live build")
			awaitPromptValue(t, runnerStarted, "runner start")
			proto := raceLookupProtocol(t, conn, sess.SessionId)
			rec := wiringInstallRecorder(proto, live.live)
			proceed.release()

			resp := awaitPromptValue(t, approvalResult, "approval response")
			if resp.Allow != tc.wantAllow || resp.Message != tc.wantMessage {
				t.Fatalf("approval response = %+v, want allow=%v message=%q", resp, tc.wantAllow, tc.wantMessage)
			}
			raceRequirePromptStopped(t, promptCh, "permission prompt", sdk.StopReasonEndTurn)

			action := rec.waitForAction(t, "SubmitApproval", func(action interactive.Action) bool {
				submit, ok := action.(interactive.SubmitApproval)
				return ok && submit.Decision == tc.wantDecision
			})
			submit := action.(interactive.SubmitApproval)
			if submit.Tool != "bash" || submit.Mode != "approval required" || submit.Identity == "" {
				t.Fatalf("SubmitApproval = %+v, want bash identity and mode", submit)
			}

			requests := client.waitPermissionRequests(t, 1)
			req := requests[0]
			if req.SessionId != sess.SessionId {
				t.Errorf("permission session id = %q, want %q", req.SessionId, sess.SessionId)
			}
			if req.ToolCall.ToolCallId != "call-1" {
				t.Errorf("permission tool call id = %q, want call-1", req.ToolCall.ToolCallId)
			}
			wantOptions := wiringApprovalOptions()
			if len(req.Options) != len(wantOptions) {
				t.Fatalf("permission options = %+v, want %d options", req.Options, len(wantOptions))
			}
			for i, want := range wantOptions {
				if req.Options[i].OptionId != want.id || req.Options[i].Name != want.name || req.Options[i].Kind != want.kind {
					t.Fatalf("permission option[%d] = %+v, want %+v", i, req.Options[i], want)
				}
			}

			if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sess.SessionId}); err != nil {
				t.Fatalf("CloseSession() error = %v", err)
			}
			proto.perm.wait()
			proto.handoff.wait()
		})
	}
}

func TestProtocolPermissionCancelWhilePendingDenies(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	permissionSeen := make(chan struct{}, 1)
	releasePermission := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releasePermission) }) })
	client.setPermission(func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		select {
		case permissionSeen <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return sdk.RequestPermissionResponse{}, ctx.Err()
		case <-releasePermission:
			return trustCancelledResponse(), nil
		}
	})
	lives := make(chan *wiringLive, 1)
	runnerStarted := make(chan struct{}, 1)
	proceed := newRaceGate()
	t.Cleanup(proceed.release)
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			runnerStarted <- struct{}{}
			if !proceed.wait(ctx) {
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			}
			responseCh := make(chan tool.ApprovalResponse, 1)
			err := live.Approver(live.EventSink()).RequestApproval(ctx, tool.ApprovalRequest{
				Tool:     tool.ToolDef{Name: "bash"},
				CallID:   "call-cancel",
				Kind:     tool.ApprovalKindPath,
				Reason:   "approval required",
				Response: responseCh,
			})
			if err != nil {
				if ctx.Err() != nil {
					return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
				}
				return interactive.RunResult{}, err
			}
			select {
			case <-responseCh:
			case <-ctx.Done():
			}
			if ctx.Err() != nil {
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			}
			return promptTestCompleted(in, "permission done"), nil
		}}
	})
	sdkClient, conn := wiringStartConnection(t, factory, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sess, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	promptCh := raceStartPrompt(ctx, sdkClient, sess.SessionId, "CANCELPERMISSIONPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	awaitPromptValue(t, runnerStarted, "runner start")
	proto := raceLookupProtocol(t, conn, sess.SessionId)
	rec := wiringInstallRecorder(proto, live.live)
	proceed.release()
	awaitPromptValue(t, permissionSeen, "permission request")

	if err := sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: sess.SessionId}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	raceRequirePromptStopped(t, promptCh, "cancelled permission prompt", sdk.StopReasonCancelled)
	rec.waitForAction(t, "deny SubmitApproval", func(action interactive.Action) bool {
		submit, ok := action.(interactive.SubmitApproval)
		return ok && submit.Decision == permissionDecisionDeny && submit.Identity != ""
	})

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sess.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	proto.perm.wait()
	proto.handoff.wait()
}

const (
	wiringParentCallID = "call-parent"
	wiringChildCallID  = "child-call"
)

// wiringRPC is one session/request_permission call the client received.
type wiringRPC struct {
	callID string
	ctx    context.Context
}

// wiringChildResult is the decision a child approval responder returned.
type wiringChildResult struct {
	resp tool.ApprovalResponse
	err  error
}

// wiringChildApproval is a session with a pending parent approval and a pending
// child approval (child-1), each waiting on a real session/request_permission RPC.
type wiringChildApproval struct {
	sdkClient    *sdk.ClientSideConnection
	proto        *sessionProtocol
	rec          *wiringRecordingActions
	sessionID    sdk.SessionId
	prompt       <-chan racePromptResult
	childRPC     context.Context
	childDone    <-chan wiringChildResult
	releaseChild func()
}

// startWiringChildApproval starts a prompt whose run waits on a parent approval
// while child-1 waits on its own approval. The child approval runs on a context
// independent of the parent run. It returns once both RPCs are pending. The
// client denies an RPC when its context ends and answers the child RPC after
// releaseChild is called.
func startWiringChildApproval(ctx context.Context, t *testing.T, subagents bool) wiringChildApproval {
	t.Helper()
	root := raceSingleRoot(t)
	rpcs := make(chan wiringRPC, 2)
	childRelease := newRaceGate()
	t.Cleanup(childRelease.release)
	client := newWiringClient()
	client.setPermission(func(rpcCtx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		rpcs <- wiringRPC{callID: string(req.ToolCall.ToolCallId), ctx: rpcCtx}
		if req.ToolCall.ToolCallId == wiringChildCallID && childRelease.wait(rpcCtx) {
			return trustSelectedResponse("allow_once"), nil
		}
		<-rpcCtx.Done()
		return sdk.RequestPermissionResponse{}, rpcCtx.Err()
	})
	lives := make(chan *wiringLive, 1)
	runnerStarted := make(chan struct{}, 1)
	proceed := newRaceGate()
	t.Cleanup(proceed.release)
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			runnerStarted <- struct{}{}
			if !proceed.wait(ctx) {
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			}
			resp, err := raceRequestApproval(ctx, live, wiringParentCallID)
			if err != nil && ctx.Err() == nil {
				return interactive.RunResult{}, err
			}
			if !resp.Allow {
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			}
			return promptTestCompleted(in, "parent done"), nil
		}}
	})
	store, err := session.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	opts := ServerOptions{Factory: factory, Store: store, LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil)}
	sdkClient, conn := startSubagentsConnection(t, opts, client, subagents)
	sess, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	prompt := raceStartPrompt(ctx, sdkClient, sess.SessionId, "CHILDAPPROVALPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	awaitPromptValue(t, runnerStarted, "runner start")
	proto := raceLookupProtocol(t, conn, sess.SessionId)
	rec := wiringInstallRecorder(proto, live.live)
	startChildDelegation(proto.sink)
	raceFlush(t, proto)

	childCtx, cancelChild := context.WithCancel(context.Background())
	t.Cleanup(cancelChild)
	childDone := make(chan wiringChildResult, 1)
	go func() {
		resp, err := raceRequestApproval(tool.WithApprovalAgentScope(childCtx, wiringChildAgentID), live.live, wiringChildCallID)
		childDone <- wiringChildResult{resp: resp, err: err}
	}()
	proceed.release()

	rpcCtxs := map[string]context.Context{}
	for range 2 {
		rpc := awaitPromptValue(t, rpcs, "approval permission request")
		rpcCtxs[rpc.callID] = rpc.ctx
	}
	wantChild := sess.SessionId
	if subagents {
		wantChild = sdk.SessionId(string(sess.SessionId) + ":" + wiringChildAgentID)
	}
	for _, req := range client.waitPermissionRequests(t, 2) {
		if req.ToolCall.ToolCallId == wiringChildCallID && req.SessionId != wantChild {
			t.Fatalf("child permission session = %q, want %q", req.SessionId, wantChild)
		}
	}
	return wiringChildApproval{
		sdkClient:    sdkClient,
		proto:        proto,
		rec:          rec,
		sessionID:    sess.SessionId,
		prompt:       prompt,
		childRPC:     rpcCtxs[wiringChildCallID],
		childDone:    childDone,
		releaseChild: childRelease.release,
	}
}

// TestProtocolPermissionCancelKeepsChildApproval covers foreground Cancel with a
// real child approval pending: the parent RPC is denied, the child RPC stays open
// until it is released, and the child decision reaches its responder.
func TestProtocolPermissionCancelKeepsChildApproval(t *testing.T) {
	cases := []struct {
		name      string
		subagents bool
	}{
		{name: "subagents capability", subagents: true},
		{name: "without subagents capability", subagents: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()
			run := startWiringChildApproval(ctx, t, tc.subagents)
			if err := run.sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: run.sessionID}); err != nil {
				t.Fatalf("Cancel() error = %v", err)
			}
			raceRequirePromptStopped(t, run.prompt, "cancelled parent prompt", sdk.StopReasonCancelled)
			run.rec.waitForAction(t, "deny parent approval", func(action interactive.Action) bool {
				submit, ok := action.(interactive.SubmitApproval)
				return ok && submit.Decision == permissionDecisionDeny
			})
			// The child RPC must still be open once the parent has been denied.
			if err := run.childRPC.Err(); err != nil {
				t.Fatalf("child permission request cancelled with the parent: %v", err)
			}

			run.releaseChild()
			child := awaitPromptValue(t, run.childDone, "child approval decision")
			if child.err != nil || !child.resp.Allow {
				t.Fatalf("child approval = %+v, err = %v, want allowed", child.resp, child.err)
			}

			if _, err := run.sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: run.sessionID}); err != nil {
				t.Fatalf("CloseSession() error = %v", err)
			}
			run.proto.perm.wait()
			run.proto.handoff.wait()
		})
	}
}
