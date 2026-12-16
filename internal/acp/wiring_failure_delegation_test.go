package acp

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

// delegationFailureRunner is the injected AgentRunner for the ACP regression
// tests. It returns a final provider error directly: no live provider, HTTP
// request, or retry loop runs here. Provider retry behaviour is covered by the
// internal/provider tests; these tests start from the error the runner returns
// after that work is done.
type delegationFailureRunner struct {
	err        error
	stopReason agent.StopReason
	calls      int
}

func (r *delegationFailureRunner) Run(context.Context, agent.RunRequest) (agent.RunState, error) {
	r.calls++
	return agent.RunState{StopReason: r.stopReason}, r.err
}

func quotaDelegationFailure() error {
	return fmt.Errorf("child run: %w", &provider.UsageLimitError{
		Kind:     provider.UsageLimitKindQuota,
		Provider: "openai",
		Model:    "gpt-5",
		Code:     "insufficient_quota",
		Message:  "You exceeded your current quota",
	})
}

// injectedFinalHTTPAPIError is the final retry-loop error a provider returns
// for an HTTP failure. It is injected as the runner's error; no provider retry
// executes in this test.
func injectedFinalHTTPAPIError() error {
	return fmt.Errorf("child run: %w", &provider.HTTPError{
		StatusCode: http.StatusServiceUnavailable,
		Status:     "503 Service Unavailable",
		Body:       "upstream overloaded",
	})
}

// TestWiringDelegationInjectedFailureSettlesChildAndParent feeds the failure
// event delegation.SpawnDelegate emits into the real ACP update sink. The
// runner returns the final provider error directly, so both provider failure
// classes are injected final errors and no retry runs. It covers both sides of
// the async acknowledgement race: failure after the acknowledgement and failure
// before it. The acknowledgement is the accepted ToolCallFinished event that
// keeps the parent call open.
func TestWiringDelegationInjectedFailureSettlesChildAndParent(t *testing.T) {
	tests := []struct {
		name        string
		newError    func() error
		stopReason  agent.StopReason
		beforeAck   bool
		wantSummary string
	}{
		{
			name:        "quota usage limit after ack",
			newError:    quotaDelegationFailure,
			stopReason:  agent.StopReasonUsageLimit,
			wantSummary: "failed: child run: provider quota exhausted (gpt-5, insufficient_quota): You exceeded your current quota \u2014 no reset time reported; check your plan and billing",
		},
		{
			name:        "quota usage limit before ack",
			newError:    quotaDelegationFailure,
			stopReason:  agent.StopReasonUsageLimit,
			beforeAck:   true,
			wantSummary: "failed: child run: provider quota exhausted (gpt-5, insufficient_quota): You exceeded your current quota \u2014 no reset time reported; check your plan and billing",
		},
		{
			name:        "injected final HTTP API error after ack",
			newError:    injectedFinalHTTPAPIError,
			stopReason:  agent.StopReasonError,
			wantSummary: "failed: child run: chat completions request failed: 503 Service Unavailable: upstream overloaded",
		},
		{
			name:        "injected final HTTP API error before ack",
			newError:    injectedFinalHTTPAPIError,
			stopReason:  agent.StopReasonError,
			beforeAck:   true,
			wantSummary: "failed: child run: chat completions request failed: 503 Service Unavailable: upstream overloaded",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newSubagentFixture(t, true)

			callID := "call-1"
			batchID := "batch-1"
			agentID := wiringChildAgentID
			if tc.beforeAck {
				// newSubagentFixture already announced call-1 and its
				// acknowledgement. Use a second occurrence so the failure reaches
				// the sink before this occurrence's acknowledgement does.
				callID = "call-2"
				batchID = "batch-2"
				agentID = "child-2"
				f.proto.sink.Emit(output.NewToolCallStartedEvent(1, "sub_agent", callID, nil))
				f.proto.sink.Emit(testAccepted(callID, batchID, agentID))
				f.proto.sink.Emit(testStarted(callID, batchID, agentID, "inspect quota failure handling"))
				raceFlush(t, f.proto)
			}
			childID := sdk.SessionId(string(f.sessionID) + ":" + agentID)

			f.client.waitNotification(t, "running child announcement", func(n sdk.SessionNotification) bool {
				return wiringChildRunningNotification(n, f.sessionID, childID)
			})

			runnerErr := tc.newError()
			runner := &delegationFailureRunner{err: runnerErr, stopReason: tc.stopReason}
			spec := delegation.Spec{
				Task:         "inspect quota failure handling",
				AgentID:      agentID,
				AgentType:    delegation.AgentTypeExplore,
				ParentCallID: callID,
				BatchID:      batchID,
			}
			result, _, _, err := delegation.SpawnDelegate(context.Background(), spec, agent.RunRequest{}, runner, f.proto.sink, nil)
			if err != nil {
				t.Fatalf("SpawnDelegate() error = %v, want nil", err)
			}
			if runner.calls != 1 {
				t.Fatalf("runner calls = %d, want 1", runner.calls)
			}
			value, ok := result.Value.(delegation.Result)
			if !ok {
				t.Fatalf("SpawnDelegate() result.Value = %T, want delegation.Result", result.Value)
			}
			if value.Status != delegation.StatusFailed {
				t.Fatalf("delegation status = %q, want %q", value.Status, delegation.StatusFailed)
			}

			raceFlush(t, f.proto)
			f.client.waitNotification(t, "failed idle child", func(n sdk.SessionNotification) bool {
				return wiringChildIdleErrorNotification(n, f.sessionID, childID)
			})
			if got := wiringChildIdleErrorCount(f.client, f.sessionID, childID); got != 1 {
				t.Errorf("child idle error notifications = %d, want 1", got)
			}

			if tc.beforeAck {
				if got := wiringTerminalToolUpdateCount(f.client, f.sessionID, sdk.ToolCallId(callID)); got != 0 {
					t.Fatalf("parent terminal updates before ack = %d, want 0", got)
				}
				f.proto.sink.Emit(testAckFinishFor(callID, batchID, agentID))
				raceFlush(t, f.proto)
			}

			f.client.waitNotification(t, "failed parent delegation call", func(n sdk.SessionNotification) bool {
				u := n.Update.ToolCallUpdate
				return n.SessionId == f.sessionID && u != nil &&
					u.ToolCallId == sdk.ToolCallId(callID) &&
					u.Status != nil && *u.Status == sdk.ToolCallStatusFailed
			})
			if got := wiringTerminalToolUpdateCount(f.client, f.sessionID, sdk.ToolCallId(callID)); got != 1 {
				t.Errorf("parent terminal tool updates = %d, want 1", got)
			}
			update := wiringLastParentUpdate(t, f.client, f.sessionID, sdk.ToolCallId(callID))
			if got := toolUpdateText(t, update); got != tc.wantSummary {
				t.Errorf("parent failure summary = %q, want %q", got, tc.wantSummary)
			}
			if got := wiringChildIdleErrorCount(f.client, f.sessionID, childID); got != 1 {
				t.Errorf("child idle error notifications after settlement = %d, want 1", got)
			}
		})
	}
}

func wiringChildRunningNotification(n sdk.SessionNotification, parentID, childID sdk.SessionId) bool {
	if n.SessionId != parentID {
		return false
	}
	sub := n.Update.SubagentUpdate
	return sub != nil && sub.SessionId == childID && sub.State != nil && sub.State.Running != nil
}

func wiringChildIdleErrorNotification(n sdk.SessionNotification, parentID, childID sdk.SessionId) bool {
	if n.SessionId != parentID {
		return false
	}
	sub := n.Update.SubagentUpdate
	if sub == nil || sub.SessionId != childID || sub.State == nil || sub.State.Idle == nil {
		return false
	}
	idleErr := sub.State.Idle.IdleStateUpdate.Error
	return idleErr != nil && idleErr.StopReason == "error"
}

func wiringChildIdleErrorCount(client *wiringClient, parentID, childID sdk.SessionId) int {
	client.mu.Lock()
	defer client.mu.Unlock()
	count := 0
	for _, n := range client.updates {
		if wiringChildIdleErrorNotification(n, parentID, childID) {
			count++
		}
	}
	return count
}

func wiringTerminalToolUpdateCount(client *wiringClient, sessionID sdk.SessionId, callID sdk.ToolCallId) int {
	client.mu.Lock()
	defer client.mu.Unlock()
	count := 0
	for _, n := range client.updates {
		if n.SessionId != sessionID {
			continue
		}
		u := n.Update.ToolCallUpdate
		if u == nil || u.ToolCallId != callID || u.Status == nil {
			continue
		}
		switch *u.Status {
		case sdk.ToolCallStatusFailed, sdk.ToolCallStatusCompleted:
			count++
		}
	}
	return count
}
