package acp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

const permissionTestTimeout = 5 * time.Second

type permissionTestClient struct {
	mu    sync.Mutex
	calls []sdk.RequestPermissionRequest
	reply func(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)
}

func (c *permissionTestClient) RequestPermission(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.calls = append(c.calls, req)
	reply := c.reply
	c.mu.Unlock()
	if reply == nil {
		return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
	}
	return reply(ctx, req)
}

func (c *permissionTestClient) SessionUpdate(context.Context, sdk.SessionNotification) error {
	return nil
}

func (c *permissionTestClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errors.New("unexpected read")
}

func (c *permissionTestClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errors.New("unexpected write")
}

func (c *permissionTestClient) requests() []sdk.RequestPermissionRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]sdk.RequestPermissionRequest(nil), c.calls...)
}

type permissionTestSubmitter struct {
	mu      sync.Mutex
	got     []interactive.SubmitApproval
	ctxErrs []error
	err     error
	notify  chan struct{}
}

func newPermissionTestSubmitter() *permissionTestSubmitter {
	return &permissionTestSubmitter{notify: make(chan struct{}, 1)}
}

func (s *permissionTestSubmitter) submit(ctx context.Context, a interactive.SubmitApproval) error {
	s.mu.Lock()
	s.got = append(s.got, a)
	s.ctxErrs = append(s.ctxErrs, ctx.Err())
	err := s.err
	s.mu.Unlock()
	select {
	case s.notify <- struct{}{}:
	default:
	}
	return err
}

func (s *permissionTestSubmitter) snapshot() []interactive.SubmitApproval {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]interactive.SubmitApproval(nil), s.got...)
}

func (s *permissionTestSubmitter) contextErrors() []error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]error(nil), s.ctxErrs...)
}

func permissionTestBridge(ctx context.Context, client clientConn, submitter *permissionTestSubmitter, sessionIDFor func(string) string) *permissionBridge {
	return newPermissionBridge(permissionBridgeOptions{
		Ctx:          ctx,
		SessionID:    "sess-1",
		Client:       client,
		Submit:       submitter.submit,
		SessionIDFor: sessionIDFor,
	})
}

func permissionTestParams(requestID, callID string) output.ApprovalEventParams {
	return output.ApprovalEventParams{
		Tool:      "bash",
		CallID:    callID,
		RequestID: requestID,
		Mode:      "approval required",
	}
}

func permissionTestEvent(agentID string, params output.ApprovalEventParams) output.Event {
	return output.WithAgentScope(output.NewApprovalRequestedEvent(params), agentID)
}

func permissionTestReplySelected(optionID string) func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		return trustSelectedResponse(optionID), nil
	}
}

func permissionWaitClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(permissionTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func permissionWaitForSubmissions(t *testing.T, s *permissionTestSubmitter, want int) []interactive.SubmitApproval {
	t.Helper()
	timer := time.NewTimer(permissionTestTimeout)
	defer timer.Stop()
	for {
		got := s.snapshot()
		if len(got) >= want {
			return got
		}
		select {
		case <-s.notify:
		case <-timer.C:
			t.Fatalf("timed out waiting for %d submissions, got %d", want, len(got))
		}
	}
}

func TestPermissionBridgeDecision(t *testing.T) {
	rpcErr := errors.New("rpc failure")
	cases := []struct {
		name  string
		reply func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)
		want  string
	}{
		{name: "allow once", reply: permissionTestReplySelected("allow_once"), want: "allow_once"},
		{name: "always allow", reply: permissionTestReplySelected("allow_always"), want: "always_allow"},
		{name: "reject", reply: permissionTestReplySelected("reject_once"), want: "deny"},
		{name: "cancelled", reply: func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
			return trustCancelledResponse(), nil
		}, want: "deny"},
		{name: "unknown option", reply: permissionTestReplySelected("allow_forever"), want: "deny"},
		{name: "rpc error", reply: func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
			return sdk.RequestPermissionResponse{}, rpcErr
		}, want: "deny"},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			client := &permissionTestClient{reply: tt.reply}
			submitter := newPermissionTestSubmitter()
			b := permissionTestBridge(context.Background(), client, submitter, nil)
			b.observe(permissionTestEvent("", permissionTestParams("req-1", "call-1")))
			b.wait()
			got := submitter.snapshot()
			if len(got) != 1 {
				t.Fatalf("submissions = %d, want 1", len(got))
			}
			if got[0].Decision != tt.want {
				t.Errorf("Decision = %q, want %q", got[0].Decision, tt.want)
			}
			if got[0].Identity != "req-1" || got[0].Tool != "bash" || got[0].Mode != "approval required" {
				t.Errorf("submission = %#v, want identity req-1, tool bash, mode approval required", got[0])
			}
		})
	}
}

func TestPermissionBridgeOptionsAndToolCallID(t *testing.T) {
	allowOnce := sdk.PermissionOption{OptionId: "allow_once", Name: "Allow", Kind: sdk.PermissionOptionKindAllowOnce}
	allowAlways := sdk.PermissionOption{OptionId: "allow_always", Name: "Always allow for this session", Kind: sdk.PermissionOptionKindAllowAlways}
	reject := sdk.PermissionOption{OptionId: "reject_once", Name: "Reject", Kind: sdk.PermissionOptionKindRejectOnce}
	noPersist := permissionTestParams("req-2", "call-2")
	noPersist.NoPersist = true
	cases := []struct {
		name           string
		params         output.ApprovalEventParams
		wantOptions    []sdk.PermissionOption
		wantToolCallID sdk.ToolCallId
	}{
		{
			name:           "always offered in fixed order",
			params:         permissionTestParams("req-1", "call-1"),
			wantOptions:    []sdk.PermissionOption{allowOnce, allowAlways, reject},
			wantToolCallID: "call-1",
		},
		{
			name:           "no persist omits always",
			params:         noPersist,
			wantOptions:    []sdk.PermissionOption{allowOnce, reject},
			wantToolCallID: "call-2",
		},
		{
			name:           "synthetic tool call id when call id missing",
			params:         permissionTestParams("req-3", ""),
			wantOptions:    []sdk.PermissionOption{allowOnce, allowAlways, reject},
			wantToolCallID: "approval-req-3",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			client := &permissionTestClient{reply: permissionTestReplySelected("allow_once")}
			submitter := newPermissionTestSubmitter()
			b := permissionTestBridge(context.Background(), client, submitter, nil)
			b.observe(permissionTestEvent("", tt.params))
			b.wait()
			requests := client.requests()
			if len(requests) != 1 {
				t.Fatalf("permission requests = %d, want 1", len(requests))
			}
			if requests[0].SessionId != "sess-1" {
				t.Errorf("SessionId = %q, want sess-1", requests[0].SessionId)
			}
			if !reflect.DeepEqual(requests[0].Options, tt.wantOptions) {
				t.Errorf("Options = %#v, want %#v", requests[0].Options, tt.wantOptions)
			}
			if requests[0].ToolCall.ToolCallId != tt.wantToolCallID {
				t.Errorf("ToolCallId = %q, want %q", requests[0].ToolCall.ToolCallId, tt.wantToolCallID)
			}
		})
	}
}

func TestPermissionBridgeSessionRouting(t *testing.T) {
	cases := []struct {
		name         string
		agentID      string
		sessionIDFor func(string) string
		want         sdk.SessionId
	}{
		{
			name:         "unscoped uses parent",
			sessionIDFor: func(string) string { return "child-session" },
			want:         "sess-1",
		},
		{
			name:    "scoped maps child",
			agentID: "child-1",
			sessionIDFor: func(agentID string) string {
				if agentID != "child-1" {
					return "unexpected"
				}
				return "child-session"
			},
			want: "child-session",
		},
		{name: "scoped defaults to parent", agentID: "child-1", want: "sess-1"},
		{
			name:         "empty mapping falls back to parent",
			agentID:      "child-1",
			sessionIDFor: func(string) string { return "" },
			want:         "sess-1",
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			client := &permissionTestClient{reply: permissionTestReplySelected("allow_once")}
			submitter := newPermissionTestSubmitter()
			b := permissionTestBridge(context.Background(), client, submitter, tt.sessionIDFor)
			b.observe(permissionTestEvent(tt.agentID, permissionTestParams("req-1", "call-1")))
			b.wait()
			requests := client.requests()
			if len(requests) != 1 {
				t.Fatalf("permission requests = %d, want 1", len(requests))
			}
			if requests[0].SessionId != tt.want {
				t.Errorf("SessionId = %q, want %q", requests[0].SessionId, tt.want)
			}
			if got := submitter.snapshot(); len(got) != 1 || got[0].Decision != "allow_once" {
				t.Errorf("submissions = %#v, want one allow_once", got)
			}
		})
	}
}

func TestPermissionBridgeObservesOnlyApprovalRequested(t *testing.T) {
	client := &permissionTestClient{reply: permissionTestReplySelected("allow_once")}
	submitter := newPermissionTestSubmitter()
	b := permissionTestBridge(context.Background(), client, submitter, nil)
	b.observe(output.NewToolCallStartedEvent(1, "bash", "call-1", map[string]any{"command": "ls"}))
	b.observe(output.Event{Type: output.EventTypeApprovalRequested, Payload: "not an approval"})
	b.wait()
	if len(client.requests()) != 0 || len(submitter.snapshot()) != 0 {
		t.Fatalf("non-approval events produced requests = %d, submissions = %d", len(client.requests()), len(submitter.snapshot()))
	}

	payload := output.ApprovalEvent{Tool: "mutate", CallID: "call-2", RequestID: "req-pointer", Mode: "path"}
	b.observe(output.Event{Type: output.EventTypeApprovalRequested, Payload: &payload})
	b.wait()
	got := submitter.snapshot()
	if len(got) != 1 || got[0].Identity != "req-pointer" || got[0].Decision != "allow_once" {
		t.Fatalf("pointer payload submissions = %#v, want one allow_once for req-pointer", got)
	}
}

func TestPermissionBridgeCancelInFlightThenLaterRequest(t *testing.T) {
	blocked := make(chan struct{})
	client := &permissionTestClient{reply: func(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		if req.ToolCall.ToolCallId == "call-1" {
			close(blocked)
			<-ctx.Done()
			return sdk.RequestPermissionResponse{}, ctx.Err()
		}
		return trustSelectedResponse("allow_once"), nil
	}}
	submitter := newPermissionTestSubmitter()
	b := permissionTestBridge(context.Background(), client, submitter, nil)
	b.observe(permissionTestEvent("", permissionTestParams("req-1", "call-1")))
	permissionWaitClosed(t, blocked, "blocked permission request")
	b.cancel()
	b.wait()
	got := submitter.snapshot()
	if len(got) != 1 || got[0].Identity != "req-1" || got[0].Decision != "deny" {
		t.Fatalf("after cancel submissions = %#v, want one deny for req-1", got)
	}
	if err := submitter.contextErrors()[0]; err != nil {
		t.Errorf("deny submit context err = %v, want live context", err)
	}

	b.observe(permissionTestEvent("", permissionTestParams("req-2", "call-2")))
	b.wait()
	got = submitter.snapshot()
	if len(got) != 2 || got[1].Identity != "req-2" || got[1].Decision != "allow_once" {
		t.Fatalf("after cancel submissions = %#v, want second allow_once for req-2", got)
	}
}

func TestPermissionBridgeParentContextCancelSubmitsDeny(t *testing.T) {
	parent, cancelParent := context.WithCancel(context.Background())
	defer cancelParent()
	blocked := make(chan struct{})
	client := &permissionTestClient{reply: func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		close(blocked)
		<-ctx.Done()
		return sdk.RequestPermissionResponse{}, ctx.Err()
	}}
	submitter := newPermissionTestSubmitter()
	b := permissionTestBridge(parent, client, submitter, nil)
	b.observe(permissionTestEvent("", permissionTestParams("req-1", "call-1")))
	permissionWaitClosed(t, blocked, "blocked permission request")
	cancelParent()
	b.wait()
	got := submitter.snapshot()
	if len(got) != 1 || got[0].Identity != "req-1" || got[0].Decision != "deny" {
		t.Fatalf("parent cancel submissions = %#v, want one deny for req-1", got)
	}
	if err := submitter.contextErrors()[0]; err != nil {
		t.Errorf("deny submit context err = %v, want live bounded context", err)
	}
}

// TestPermissionBridgeCancelKeepsScopedRequest covers foreground cancel: the
// unscoped request is denied while the child request stays pending until its
// RPC is answered, in both session routing modes.
func TestPermissionBridgeCancelKeepsScopedRequest(t *testing.T) {
	cases := []struct {
		name         string
		sessionIDFor func(string) string
		wantChild    sdk.SessionId
	}{
		{
			name:         "child routed to child session",
			sessionIDFor: func(agentID string) string { return "sess-1:" + agentID },
			wantChild:    "sess-1:code-1",
		},
		{name: "child routed to parent session", wantChild: "sess-1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			childCtxs := make(chan context.Context, 1)
			parentCtxs := make(chan context.Context, 1)
			childRelease := newRaceGate()
			t.Cleanup(childRelease.release)
			client := &permissionTestClient{reply: func(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
				if req.ToolCall.ToolCallId == "call-child" {
					childCtxs <- ctx
					if childRelease.wait(ctx) {
						return trustSelectedResponse("allow_once"), nil
					}
					return sdk.RequestPermissionResponse{}, ctx.Err()
				}
				parentCtxs <- ctx
				<-ctx.Done()
				return sdk.RequestPermissionResponse{}, ctx.Err()
			}}
			submitter := newPermissionTestSubmitter()
			b := permissionTestBridge(context.Background(), client, submitter, tc.sessionIDFor)
			b.observe(permissionTestEvent("code-1", permissionTestParams("req-child", "call-child")))
			b.observe(permissionTestEvent("", permissionTestParams("req-parent", "call-parent")))
			childCtx := awaitPromptValue(t, childCtxs, "child permission request")
			parentCtx := awaitPromptValue(t, parentCtxs, "parent permission request")
			var childSession sdk.SessionId
			for _, req := range client.requests() {
				if req.ToolCall.ToolCallId == "call-child" {
					childSession = req.SessionId
				}
			}
			if childSession != tc.wantChild {
				t.Fatalf("child SessionId = %q, want %q", childSession, tc.wantChild)
			}

			b.cancel()
			if parentCtx.Err() == nil {
				t.Fatal("cancel left the foreground request running")
			}
			if err := childCtx.Err(); err != nil {
				t.Fatalf("cancel aborted the child request: %v", err)
			}
			got := permissionWaitForSubmissions(t, submitter, 1)
			if got[0].Identity != "req-parent" || got[0].Decision != permissionDecisionDeny {
				t.Fatalf("submissions after cancel = %#v, want deny for req-parent", got)
			}

			childRelease.release()
			b.wait()
			got = submitter.snapshot()
			if len(got) != 2 || got[1].Identity != "req-child" || got[1].Decision != permissionDecisionAllowOnce {
				t.Fatalf("submissions = %#v, want allow_once for req-child after release", got)
			}
		})
	}
}

// TestPermissionBridgeCloseCancelsScopedRequest covers teardown: close aborts a
// pending child request, and its deny is submitted before wait returns.
func TestPermissionBridgeCloseCancelsScopedRequest(t *testing.T) {
	childCtxs := make(chan context.Context, 1)
	client := &permissionTestClient{reply: func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		childCtxs <- ctx
		<-ctx.Done()
		return sdk.RequestPermissionResponse{}, ctx.Err()
	}}
	submitter := newPermissionTestSubmitter()
	b := permissionTestBridge(context.Background(), client, submitter, func(agentID string) string { return "sess-1:" + agentID })
	b.observe(permissionTestEvent("code-1", permissionTestParams("req-child", "call-child")))
	childCtx := awaitPromptValue(t, childCtxs, "child permission request")
	b.close()
	if childCtx.Err() == nil {
		t.Fatal("close left the child request running")
	}
	b.wait()
	got := submitter.snapshot()
	if len(got) != 1 || got[0].Identity != "req-child" || got[0].Decision != permissionDecisionDeny {
		t.Fatalf("close submissions = %#v, want deny for req-child", got)
	}
}

func TestPermissionBridgeChildIdleCancelsChildRequest(t *testing.T) {
	childBlocked := make(chan struct{})
	parentBlocked := make(chan struct{})
	releaseParent := make(chan struct{})
	client := &permissionTestClient{reply: func(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		if req.SessionId == "sess-1:code-1" {
			close(childBlocked)
			<-ctx.Done()
			return sdk.RequestPermissionResponse{}, ctx.Err()
		}
		close(parentBlocked)
		<-releaseParent
		return trustSelectedResponse("allow_once"), nil
	}}
	submitter := newPermissionTestSubmitter()
	var tracker *delegationTracker
	b := permissionTestBridge(context.Background(), client, submitter, func(agentID string) string {
		id, _ := tracker.childTarget(agentID)
		return id
	})
	tracker = newDelegationTracker(delegationTrackerOptions{
		parentSessionID: "sess-1",
		caps:            clientCapabilities{subagents: true},
		onChildIdle:     b.cancelSession,
	})
	tracker.Handle(testStarted("call-1", "batch-1", "code-1", "do work"))
	b.observe(permissionTestEvent("code-1", permissionTestParams("req-child", "call-child")))
	b.observe(permissionTestEvent("", permissionTestParams("req-parent", "call-parent")))
	permissionWaitClosed(t, childBlocked, "child permission request")
	permissionWaitClosed(t, parentBlocked, "parent permission request")

	tracker.Handle(testCompleteFor("call-1", "batch-1", "code-1"))
	got := permissionWaitForSubmissions(t, submitter, 1)
	if got[0].Identity != "req-child" || got[0].Decision != "deny" {
		t.Fatalf("child idle submissions = %#v, want one deny for req-child", got)
	}

	close(releaseParent)
	b.wait()
	got = submitter.snapshot()
	if len(got) != 2 || got[1].Identity != "req-parent" || got[1].Decision != "allow_once" {
		t.Fatalf("submissions = %#v, want req-child deny then req-parent allow_once", got)
	}
}

func TestPermissionBridgeObserveIsNonBlocking(t *testing.T) {
	blocked := make(chan struct{})
	release := make(chan struct{})
	client := &permissionTestClient{reply: func(_ context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		if req.ToolCall.ToolCallId == "call-1" {
			close(blocked)
			<-release
			return trustSelectedResponse("allow_once"), nil
		}
		return trustSelectedResponse("allow_always"), nil
	}}
	submitter := newPermissionTestSubmitter()
	b := permissionTestBridge(context.Background(), client, submitter, nil)

	observed := make(chan struct{})
	go func() {
		b.observe(permissionTestEvent("", permissionTestParams("req-1", "call-1")))
		close(observed)
	}()
	permissionWaitClosed(t, observed, "observe of blocked request")
	permissionWaitClosed(t, blocked, "blocked permission request")

	b.observe(permissionTestEvent("", permissionTestParams("req-2", "call-2")))
	got := permissionWaitForSubmissions(t, submitter, 1)
	if got[0].Identity != "req-2" || got[0].Decision != "always_allow" {
		t.Fatalf("first submission = %#v, want req-2 always_allow while req-1 is blocked", got[0])
	}
	close(release)
	b.wait()
	got = submitter.snapshot()
	decisions := map[string]string{}
	for _, submission := range got {
		decisions[submission.Identity] = submission.Decision
	}
	if len(got) != 2 || decisions["req-1"] != "allow_once" || decisions["req-2"] != "always_allow" {
		t.Fatalf("submissions = %#v, want req-1 allow_once and req-2 always_allow", got)
	}
}

func TestPermissionBridgeSubmitErrorIsLogged(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	client := &permissionTestClient{reply: permissionTestReplySelected("allow_once")}
	submitter := newPermissionTestSubmitter()
	submitter.err = errors.New("approval channel closed")
	b := newPermissionBridge(permissionBridgeOptions{
		Ctx:       context.Background(),
		SessionID: "sess-1",
		Client:    client,
		Submit:    submitter.submit,
		Logger:    logger,
	})
	b.observe(permissionTestEvent("", permissionTestParams("req-1", "call-1")))
	b.wait()
	if !strings.Contains(logs.String(), "approval channel closed") {
		t.Fatalf("log output = %q, want the submit error", logs.String())
	}
}
