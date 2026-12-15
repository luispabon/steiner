package acp

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

// TestProtocolHandoffSettlementFailureResolvesPrompt covers B1: a settlement
// failure after the continuation submission id was adopted must release the
// owner instead of hanging the prompt.
func TestProtocolHandoffSettlementFailureResolvesPrompt(t *testing.T) {
	root := raceSingleRoot(t)
	client := newWiringClient()
	recorderReady := make(chan struct{})
	client.setPermission(func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		select {
		case <-recorderReady:
			return trustSelectedResponse(string(handoffAllowProposedOption)), nil
		case <-ctx.Done():
			return sdk.RequestPermissionResponse{}, ctx.Err()
		}
	})
	lives := make(chan *wiringLive, 1)
	runStarts := make(chan int, 4)
	var calls atomic.Int32
	factory := wiringFactory(lives, func(SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{
			configure: func(cfg *config.Config) {
				cfg.Models.Definitions = map[string]config.ModelConfig{"bad-handoff-model": {}}
				cfg.Models.Effective.WorkflowHandoff = map[string]string{"implement": "bad-handoff-model"}
			},
			runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
				call := int(calls.Add(1))
				runStarts <- call
				if call != 1 {
					return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
				}
				resp, err := live.WorkflowHandoffResponder(live.EventSink()).RequestWorkflowHandoff(ctx, wiringHandoffRequest())
				if err != nil {
					return interactive.RunResult{}, err
				}
				if !resp.Accepted {
					return interactive.RunResult{}, fmt.Errorf("workflow handoff accepted = false, want true")
				}
				live.EventSink().Emit(output.NewStopReasonEvent(1, string(agent.StopReasonWorkflowHandoff), nil))
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonWorkflowHandoff}, nil
			},
		}
	})
	sdkClient, conn := wiringStartConnection(t, factory, client)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sess, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	promptCh := raceStartPrompt(ctx, sdkClient, sess.SessionId, "FAILEDHANDOFFPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	proto := raceLookupProtocol(t, conn, sess.SessionId)
	rec := wiringInstallRecorder(proto, live.live)
	close(recorderReady)
	if got := awaitPromptValue(t, runStarts, "first run start"); got != 1 {
		t.Fatalf("first run call = %d, want 1", got)
	}
	client.waitPermissionRequests(t, 1)

	raceRequirePromptStopped(t, promptCh, "failed handoff prompt", sdk.StopReasonEndTurn)
	if got := calls.Load(); got != 1 {
		t.Errorf("run calls = %d, want 1", got)
	}
	if got := wiringHandoffDecisions(rec); !slices.Equal(got, []string{"accept"}) {
		t.Fatalf("handoff decisions = %v, want [accept]", got)
	}

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sess.SessionId}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceWaitSinkDone(t, proto)
}
