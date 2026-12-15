package acp

import (
	"context"
	"sync"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tool"
)

// TestProtocolPermissionCloseWhilePendingDenies covers N10: a pending
// permission request is denied when the session closes, before close returns.
func TestProtocolPermissionCloseWhilePendingDenies(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	permissionSeen := make(chan struct{}, 1)
	client.setPermission(func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		select {
		case permissionSeen <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return sdk.RequestPermissionResponse{}, ctx.Err()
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
				CallID:   "call-close",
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
	promptCh := raceStartPrompt(ctx, sdkClient, sess.SessionId, "CLOSEPERMISSIONPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	awaitPromptValue(t, runnerStarted, "runner start")
	proto := raceLookupProtocol(t, conn, sess.SessionId)
	rec := wiringInstallRecorder(proto, live.live)
	proceed.release()
	awaitPromptValue(t, permissionSeen, "permission request")

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sess.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	rec.waitForAction(t, "deny SubmitApproval on close", func(action interactive.Action) bool {
		submit, ok := action.(interactive.SubmitApproval)
		return ok && submit.Decision == permissionDecisionDeny && submit.Identity != ""
	})
	raceRequirePromptStopped(t, promptCh, "closed permission prompt", sdk.StopReasonCancelled)
	raceWaitSinkDone(t, proto)
}

// TestProtocolHandoffCloseWhilePendingDismisses covers the handoff side of N4:
// closing the session cancels a pending handoff permission request and waits for
// its dismiss to submit before returning.
func TestProtocolHandoffCloseWhilePendingDismisses(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	permissionSeen := make(chan struct{}, 1)
	var permissionOnce sync.Once
	client.setPermission(func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		permissionOnce.Do(func() { permissionSeen <- struct{}{} })
		<-ctx.Done()
		return sdk.RequestPermissionResponse{}, ctx.Err()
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
			resp, err := live.WorkflowHandoffResponder(live.EventSink()).RequestWorkflowHandoff(ctx, wiringHandoffRequest())
			if err != nil {
				return interactive.RunResult{}, err
			}
			if resp.Accepted {
				return interactive.RunResult{}, context.Canceled
			}
			return promptTestCompleted(in, "handoff dismissed"), nil
		}}
	})
	sdkClient, conn := wiringStartConnection(t, factory, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sess, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	promptCh := raceStartPrompt(ctx, sdkClient, sess.SessionId, "CLOSEHANDOFFPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	awaitPromptValue(t, runnerStarted, "runner start")
	proto := raceLookupProtocol(t, conn, sess.SessionId)
	rec := wiringInstallRecorder(proto, live.live)
	proceed.release()
	awaitPromptValue(t, permissionSeen, "handoff permission request")

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sess.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	rec.waitForAction(t, "dismiss SubmitWorkflowHandoff on close", func(action interactive.Action) bool {
		submit, ok := action.(interactive.SubmitWorkflowHandoff)
		return ok && submit.Decision == handoffDecisionDismiss
	})
	raceRequirePromptStopped(t, promptCh, "closed handoff prompt", sdk.StopReasonCancelled)
	raceWaitSinkDone(t, proto)
}

// TestProtocolPermissionCloseCancelsChildApproval covers teardown with a real
// parent and child approval pending: close denies both RPCs before it returns,
// in both capability modes.
func TestProtocolPermissionCloseCancelsChildApproval(t *testing.T) {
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
			if _, err := run.sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: run.sessionID}); err != nil {
				t.Fatalf("CloseSession() error = %v", err)
			}
			run.proto.perm.wait()
			denies := 0
			for _, action := range run.rec.snapshot() {
				if submit, ok := action.(interactive.SubmitApproval); ok && submit.Decision == permissionDecisionDeny {
					denies++
				}
			}
			if denies != 2 {
				t.Fatalf("deny submissions on close = %d, want 2 (parent and child)", denies)
			}
			raceRequirePromptStopped(t, run.prompt, "closed child approval prompt", sdk.StopReasonCancelled)
			raceWaitSinkDone(t, run.proto)
		})
	}
}
