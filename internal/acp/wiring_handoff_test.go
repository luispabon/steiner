package acp

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/tool"
)

func wiringHandoffRequest() tool.WorkflowHandoffRequest {
	return tool.WorkflowHandoffRequest{
		Next:       "implement",
		Target:     ".steiner/plans/step-9",
		Message:    "Plan approved",
		Submission: "continue implement",
	}
}

func wiringHandoffDecisions(rec *wiringRecordingActions) []string {
	var out []string
	for _, action := range rec.snapshot() {
		if submit, ok := action.(interactive.SubmitWorkflowHandoff); ok {
			out = append(out, submit.Decision)
		}
	}
	return out
}

func TestProtocolHandoffAcceptContinuesOwner(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	acceptPermission := newRaceGate()
	t.Cleanup(acceptPermission.release)
	client.setPermission(func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		if !acceptPermission.wait(ctx) {
			return sdk.RequestPermissionResponse{}, ctx.Err()
		}
		return trustSelectedResponse(string(handoffAllowProposedOption)), nil
	})
	lives := make(chan *wiringLive, 1)
	runStarts := make(chan int, 4)
	releaseSecond := newRaceGate()
	t.Cleanup(releaseSecond.release)
	var calls atomic.Int32
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			call := int(calls.Add(1))
			runStarts <- call
			switch call {
			case 1:
				resp, err := live.WorkflowHandoffResponder(live.EventSink()).RequestWorkflowHandoff(ctx, wiringHandoffRequest())
				if err != nil {
					return interactive.RunResult{}, err
				}
				if !resp.Accepted {
					return interactive.RunResult{}, fmt.Errorf("workflow handoff accepted = false, want true")
				}
				live.EventSink().Emit(evt.NewStopReasonEvent(1, string(agent.StopReasonWorkflowHandoff), nil))
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonWorkflowHandoff}, nil
			case 2:
				if releaseSecond.wait(ctx) {
					return promptTestCompleted(in, "workflow done"), nil
				}
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			default:
				return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
			}
		}}
	})
	sdkClient, conn := wiringStartConnection(t, factory, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sess, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	promptCh := raceStartPrompt(ctx, sdkClient, sess.SessionId, "HANDOFFPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	proto := raceLookupProtocol(t, conn, sess.SessionId)
	rec := wiringInstallRecorder(proto, live.live)
	initialSessionID := live.live.SessionID()
	initialThreadID := live.live.ThreadID()
	if initialThreadID == "" {
		t.Fatal("initial thread id is empty")
	}
	if got := awaitPromptValue(t, runStarts, "first run start"); got != 1 {
		t.Fatalf("first run call = %d, want 1", got)
	}

	requests := client.waitPermissionRequests(t, 1)
	acceptPermission.release()
	req := requests[0]
	if req.SessionId != sess.SessionId {
		t.Errorf("handoff permission session id = %q, want %q", req.SessionId, sess.SessionId)
	}
	if req.ToolCall.ToolCallId != "handoff-implement" {
		t.Errorf("handoff tool call id = %q, want handoff-implement", req.ToolCall.ToolCallId)
	}
	assertHandoffOptions(t, req.Options, []handoffOptionWant{
		{id: handoffAllowProposedOption, name: "Start /implement", kind: sdk.PermissionOptionKindAllowOnce},
		{id: handoffRejectOption, name: "Decline", kind: sdk.PermissionOptionKindRejectOnce},
	})

	if got := awaitPromptValue(t, runStarts, "second run start"); got != 2 {
		t.Fatalf("second run call = %d, want 2", got)
	}
	raceRequirePending(t, promptCh, "handoff prompt while the next turn is blocked")
	raceFlush(t, proto)

	snap := raceOwnershipSnapshot(proto)
	if snap.ownerID != "acp-2" || !snap.acked || snap.cancelled {
		t.Fatalf("owner after handoff launch = %+v, want acked acp-2", snap)
	}
	client.waitAgentChunk(t, sess.SessionId, "Context cleared, starting /implement")
	if got := live.live.ThreadID(); got != initialThreadID {
		t.Fatalf("thread id after settlement = %q, want unchanged %q", got, initialThreadID)
	}
	if got := live.live.SessionID(); got == initialSessionID || got == "" {
		t.Fatalf("session id after settlement = %q, want new id distinct from %q", got, initialSessionID)
	}
	if got := wiringHandoffDecisions(rec); !slices.Equal(got, []string{"accept"}) {
		t.Fatalf("handoff decisions = %v, want [accept]", got)
	}

	releaseSecond.release()
	raceRequirePromptStopped(t, promptCh, "handoff prompt", sdk.StopReasonEndTurn)
	if got := calls.Load(); got != 2 {
		t.Errorf("run calls = %d, want 2", got)
	}
	wantAcceptances := []string{
		"user_input:acp-1:HANDOFFPROMPT",
		"user_input:acp-2:continue implement",
	}
	if got := raceAcceptanceSummary(live.tap); !slices.Equal(got, wantAcceptances) {
		t.Fatalf("acceptances = %v, want %v", got, wantAcceptances)
	}

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sess.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceWaitSinkDone(t, proto)
	proto.perm.wait()
	proto.handoff.wait()
}

func TestProtocolHandoffDeclineKeepsSession(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	declinePermission := newRaceGate()
	t.Cleanup(declinePermission.release)
	client.setPermission(func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		if !declinePermission.wait(ctx) {
			return sdk.RequestPermissionResponse{}, ctx.Err()
		}
		return trustSelectedResponse(string(handoffRejectOption)), nil
	})
	lives := make(chan *wiringLive, 1)
	runStarts := make(chan int, 4)
	var calls atomic.Int32
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			call := int(calls.Add(1))
			runStarts <- call
			if call != 1 {
				return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
			}
			resp, err := live.WorkflowHandoffResponder(live.EventSink()).RequestWorkflowHandoff(ctx, wiringHandoffRequest())
			if err != nil {
				return interactive.RunResult{}, err
			}
			if resp.Accepted {
				return interactive.RunResult{}, fmt.Errorf("workflow handoff accepted = true, want false")
			}
			return promptTestCompleted(in, "handoff declined"), nil
		}}
	})
	sdkClient, conn := wiringStartConnection(t, factory, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sess, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	promptCh := raceStartPrompt(ctx, sdkClient, sess.SessionId, "HANDOFFDECLINEPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	proto := raceLookupProtocol(t, conn, sess.SessionId)
	rec := wiringInstallRecorder(proto, live.live)
	initialSessionID := live.live.SessionID()
	initialThreadID := live.live.ThreadID()
	if got := awaitPromptValue(t, runStarts, "first run start"); got != 1 {
		t.Fatalf("first run call = %d, want 1", got)
	}
	client.waitPermissionRequests(t, 1)
	declinePermission.release()

	raceRequirePromptStopped(t, promptCh, "declined handoff prompt", sdk.StopReasonEndTurn)
	raceFlush(t, proto)
	rec.waitForAction(t, "dismiss SubmitWorkflowHandoff", func(action interactive.Action) bool {
		submit, ok := action.(interactive.SubmitWorkflowHandoff)
		return ok && submit.Decision == handoffDecisionDismiss
	})
	if got := wiringHandoffDecisions(rec); !slices.Equal(got, []string{"dismiss"}) {
		t.Fatalf("handoff decisions = %v, want [dismiss]", got)
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("run calls = %d, want 1", got)
	}
	if got := live.live.SessionID(); got != initialSessionID {
		t.Errorf("session id after declined handoff = %q, want unchanged %q", got, initialSessionID)
	}
	if got := live.live.ThreadID(); got != initialThreadID {
		t.Errorf("thread id after declined handoff = %q, want unchanged %q", got, initialThreadID)
	}
	if got := raceCountInConversation(live.live.Conversation(), "HANDOFFDECLINEPROMPT"); got != 1 {
		t.Errorf("prompt occurrences in conversation = %d, want 1", got)
	}
	for _, chunk := range client.agentChunkTexts(sess.SessionId) {
		if chunk == "Context cleared, starting /implement" {
			t.Error("declined handoff sent a settlement notice")
		}
	}

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sess.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceWaitSinkDone(t, proto)
	proto.perm.wait()
	proto.handoff.wait()
}
