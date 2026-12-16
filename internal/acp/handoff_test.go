package acp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

const handoffTestTimeout = 5 * time.Second

type handoffTestClient struct {
	requests chan sdk.RequestPermissionRequest
	respond  func(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)

	mu      sync.Mutex
	updates []sdk.SessionNotification
}

func (c *handoffTestClient) RequestPermission(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.requests <- req
	if c.respond != nil {
		return c.respond(ctx, req)
	}
	return trustCancelledResponse(), nil
}

func (c *handoffTestClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params)
	c.mu.Unlock()
	return nil
}

func (*handoffTestClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errors.New("unexpected read")
}

func (*handoffTestClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errors.New("unexpected write")
}

type handoffTestSession struct {
	proposed string
	current  string
	onSettle func(interactive.WorkflowHandoffLaunch)
	settle   func(ctx context.Context, launch interactive.WorkflowHandoffLaunch) error

	mu       sync.Mutex
	launches []interactive.WorkflowHandoffLaunch
}

func (s *handoffTestSession) WorkflowHandoffModelSelection(string) interactive.WorkflowHandoffModelSelection {
	return interactive.WorkflowHandoffModelSelection{ModelAlias: s.proposed}
}

func (s *handoffTestSession) CurrentModelAlias() string { return s.current }

func (s *handoffTestSession) SettleWorkflowHandoff(ctx context.Context, launch interactive.WorkflowHandoffLaunch) error {
	s.mu.Lock()
	s.launches = append(s.launches, launch)
	s.mu.Unlock()
	if s.onSettle != nil {
		s.onSettle(launch)
	}
	if s.settle != nil {
		return s.settle(ctx, launch)
	}
	return nil
}

func (s *handoffTestSession) recordedLaunches() []interactive.WorkflowHandoffLaunch {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]interactive.WorkflowHandoffLaunch(nil), s.launches...)
}

type handoffTestHarness struct {
	client  *handoffTestClient
	session *handoffTestSession
	bridge  *handoffBridge
	actions chan interactive.Action
	trace   chan string
	ids     atomic.Int64
}

func newHandoffTestHarness(t *testing.T) *handoffTestHarness {
	t.Helper()
	h := &handoffTestHarness{
		client:  &handoffTestClient{requests: make(chan sdk.RequestPermissionRequest, 8)},
		session: &handoffTestSession{},
		actions: make(chan interactive.Action, 8),
		trace:   make(chan string, 32),
	}
	h.session.onSettle = func(interactive.WorkflowHandoffLaunch) {
		h.trace <- "settle"
	}
	h.bridge = newHandoffBridge(handoffBridgeOptions{
		Ctx:       t.Context(),
		SessionID: "sess-handoff",
		Client:    h.client,
		Handle: func(_ context.Context, action interactive.Action) error {
			h.actions <- action
			h.trace <- "handle:" + handoffDecisionName(action)
			return nil
		},
		Session:         func() handoffSession { return h.session },
		NewSubmissionID: func() string { return fmt.Sprintf("acp-%d", h.ids.Add(1)) },
		Notify:          func(_ context.Context, text string) { h.trace <- "notify:" + text },
		Refresh:         func(context.Context) { h.trace <- "refresh" },
		OnSettled:       func() { h.trace <- "onsettled" },
		Logger:          slog.New(slog.DiscardHandler),
	})
	t.Cleanup(func() {
		h.bridge.cancel()
		h.bridge.wait()
	})
	return h
}

func handoffDecisionName(action interactive.Action) string {
	if submit, ok := action.(interactive.SubmitWorkflowHandoff); ok {
		return submit.Decision
	}
	return fmt.Sprintf("%T", action)
}

type handoffOptionWant struct {
	id   sdk.PermissionOptionId
	name string
	kind sdk.PermissionOptionKind
}

func assertHandoffOptions(t *testing.T, got []sdk.PermissionOption, want []handoffOptionWant) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("options = %+v, want %d options", got, len(want))
	}
	for i := range want {
		if got[i].OptionId != want[i].id || got[i].Name != want[i].name || got[i].Kind != want[i].kind {
			t.Fatalf("option[%d] = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func assertHandoffDecision(t *testing.T, action interactive.Action, want string) {
	t.Helper()
	submit, ok := action.(interactive.SubmitWorkflowHandoff)
	if !ok {
		t.Fatalf("action = %T, want interactive.SubmitWorkflowHandoff", action)
	}
	if submit.Decision != want {
		t.Fatalf("decision = %q, want %q", submit.Decision, want)
	}
}

func waitHandoffValue[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(handoffTestTimeout):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func waitHandoffTrace(t *testing.T, ch <-chan string, want string) {
	t.Helper()
	if got := waitHandoffValue(t, ch, want); got != want {
		t.Fatalf("trace = %q, want %q", got, want)
	}
}

func assertNoHandoffValue[T any](t *testing.T, ch <-chan T, what string) {
	t.Helper()
	select {
	case v := <-ch:
		t.Fatalf("unexpected %s: %v", what, v)
	default:
	}
}

func TestHandoffBridgeAcceptWithProposedModel(t *testing.T) {
	h := newHandoffTestHarness(t)
	h.session.proposed = "claude-sonnet"
	h.session.current = "gpt-5"
	h.client.respond = func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		return trustSelectedResponse(string(handoffAllowProposedOption)), nil
	}

	h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("implement", ".steiner/plans/step-9", "Plan approved", ""))

	req := waitHandoffValue(t, h.client.requests, "permission request")
	if req.SessionId != "sess-handoff" {
		t.Fatalf("session id = %q, want sess-handoff", req.SessionId)
	}
	if req.ToolCall.ToolCallId != "handoff-implement" {
		t.Fatalf("tool call id = %q, want handoff-implement", req.ToolCall.ToolCallId)
	}
	if req.ToolCall.Kind == nil || *req.ToolCall.Kind != sdk.ToolKindSwitchMode {
		t.Fatalf("tool call kind = %v, want %q", req.ToolCall.Kind, sdk.ToolKindSwitchMode)
	}
	if got := trustMarkdownFromRequest(t, req); got != "Plan approved\nPlanning folder: .steiner/plans/step-9" {
		t.Fatalf("tool call content = %q, want message and planning folder", got)
	}
	assertHandoffOptions(t, req.Options, []handoffOptionWant{
		{id: handoffAllowProposedOption, name: "Start /implement with claude-sonnet", kind: sdk.PermissionOptionKindAllowOnce},
		{id: handoffAllowCurrentOption, name: "Start /implement with gpt-5", kind: sdk.PermissionOptionKindAllowOnce},
		{id: handoffRejectOption, name: "Decline", kind: sdk.PermissionOptionKindRejectOnce},
	})

	action := waitHandoffValue(t, h.actions, "accept action")
	assertHandoffDecision(t, action, "accept")
	waitHandoffTrace(t, h.trace, "handle:accept")
	if !h.bridge.busy() {
		t.Fatal("busy = false after accept, want true until settlement")
	}
	assertNoHandoffValue(t, h.trace, "settlement before the workflow_handoff stop reason")

	h.bridge.observe(output.NewStopReasonEvent(1, "end_turn", nil))
	assertNoHandoffValue(t, h.trace, "settlement on a non-handoff stop reason")

	h.bridge.observe(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	waitHandoffTrace(t, h.trace, "notify:Context cleared, starting /implement")
	waitHandoffTrace(t, h.trace, "settle")
	waitHandoffTrace(t, h.trace, "refresh")
	waitHandoffTrace(t, h.trace, "onsettled")
	h.bridge.wait()
	if h.bridge.busy() {
		t.Fatal("busy = true after settlement, want false")
	}
	assertNoHandoffValue(t, h.trace, "trace after settlement")

	launches := h.session.recordedLaunches()
	want := interactive.WorkflowHandoffLaunch{
		Next:         "implement",
		Target:       ".steiner/plans/step-9",
		ModelAlias:   "claude-sonnet",
		SubmissionID: "acp-1",
	}
	if len(launches) != 1 || launches[0] != want {
		t.Fatalf("launches = %+v, want [%+v]", launches, want)
	}
}

func TestHandoffBridgeAcceptWithCurrentModel(t *testing.T) {
	h := newHandoffTestHarness(t)
	h.session.proposed = "claude-opus"
	h.session.current = "gpt-5-mini"
	h.client.respond = func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		return trustSelectedResponse(string(handoffAllowCurrentOption)), nil
	}

	h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("review", ".steiner/plans/step-9", "ready for review", "Review the implementation"))

	req := waitHandoffValue(t, h.client.requests, "permission request")
	assertHandoffOptions(t, req.Options, []handoffOptionWant{
		{id: handoffAllowProposedOption, name: "Start /review with claude-opus", kind: sdk.PermissionOptionKindAllowOnce},
		{id: handoffAllowCurrentOption, name: "Start /review with gpt-5-mini", kind: sdk.PermissionOptionKindAllowOnce},
		{id: handoffRejectOption, name: "Decline", kind: sdk.PermissionOptionKindRejectOnce},
	})

	action := waitHandoffValue(t, h.actions, "accept action")
	assertHandoffDecision(t, action, "accept")
	waitHandoffTrace(t, h.trace, "handle:accept")
	h.bridge.observe(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	waitHandoffTrace(t, h.trace, "notify:Context cleared, starting /review")
	waitHandoffTrace(t, h.trace, "settle")
	waitHandoffTrace(t, h.trace, "refresh")
	waitHandoffTrace(t, h.trace, "onsettled")
	h.bridge.wait()

	launches := h.session.recordedLaunches()
	want := interactive.WorkflowHandoffLaunch{
		Next:         "review",
		Target:       ".steiner/plans/step-9",
		Submission:   "Review the implementation",
		ModelAlias:   "gpt-5-mini",
		SubmissionID: "acp-1",
	}
	if len(launches) != 1 || launches[0] != want {
		t.Fatalf("launches = %+v, want [%+v]", launches, want)
	}
}

func TestHandoffPermissionRequestOptions(t *testing.T) {
	tests := []struct {
		name     string
		proposed string
		current  string
		want     []handoffOptionWant
	}{
		{
			name:     "proposed differs from current",
			proposed: "claude-sonnet",
			current:  "gpt-5",
			want: []handoffOptionWant{
				{id: handoffAllowProposedOption, name: "Start /implement with claude-sonnet", kind: sdk.PermissionOptionKindAllowOnce},
				{id: handoffAllowCurrentOption, name: "Start /implement with gpt-5", kind: sdk.PermissionOptionKindAllowOnce},
				{id: handoffRejectOption, name: "Decline", kind: sdk.PermissionOptionKindRejectOnce},
			},
		},
		{
			name:     "current matches proposed",
			proposed: "claude-sonnet",
			current:  "claude-sonnet",
			want: []handoffOptionWant{
				{id: handoffAllowProposedOption, name: "Start /implement with claude-sonnet", kind: sdk.PermissionOptionKindAllowOnce},
				{id: handoffRejectOption, name: "Decline", kind: sdk.PermissionOptionKindRejectOnce},
			},
		},
		{
			name:     "no proposed model",
			proposed: "",
			current:  "gpt-5",
			want: []handoffOptionWant{
				{id: handoffAllowProposedOption, name: "Start /implement", kind: sdk.PermissionOptionKindAllowOnce},
				{id: handoffAllowCurrentOption, name: "Start /implement with gpt-5", kind: sdk.PermissionOptionKindAllowOnce},
				{id: handoffRejectOption, name: "Decline", kind: sdk.PermissionOptionKindRejectOnce},
			},
		},
		{
			name:     "no current model",
			proposed: "claude-sonnet",
			current:  "",
			want: []handoffOptionWant{
				{id: handoffAllowProposedOption, name: "Start /implement with claude-sonnet", kind: sdk.PermissionOptionKindAllowOnce},
				{id: handoffRejectOption, name: "Decline", kind: sdk.PermissionOptionKindRejectOnce},
			},
		},
		{
			name:     "no models",
			proposed: "",
			current:  "",
			want: []handoffOptionWant{
				{id: handoffAllowProposedOption, name: "Start /implement", kind: sdk.PermissionOptionKindAllowOnce},
				{id: handoffRejectOption, name: "Decline", kind: sdk.PermissionOptionKindRejectOnce},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := handoffPermissionRequest("sess-handoff", "implement", ".steiner/plans/step-9", "", tt.proposed, tt.current)
			assertHandoffOptions(t, req.Options, tt.want)
		})
	}
}

func TestHandoffBridgeDeclinesWithoutSettling(t *testing.T) {
	tests := []struct {
		name     string
		proposed string
		current  string
		respond  func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)
	}{
		{
			name:     "reject option selected",
			proposed: "claude-sonnet",
			current:  "gpt-5",
			respond: func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
				return trustSelectedResponse(string(handoffRejectOption)), nil
			},
		},
		{
			name:     "cancelled outcome",
			proposed: "claude-sonnet",
			current:  "gpt-5",
			respond: func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
				return trustCancelledResponse(), nil
			},
		},
		{
			name:     "unknown option",
			proposed: "claude-sonnet",
			current:  "gpt-5",
			respond: func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
				return trustSelectedResponse("bogus"), nil
			},
		},
		{
			name:     "current option when not offered",
			proposed: "claude-sonnet",
			current:  "claude-sonnet",
			respond: func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
				return trustSelectedResponse(string(handoffAllowCurrentOption)), nil
			},
		},
		{
			name:     "permission request error",
			proposed: "claude-sonnet",
			current:  "gpt-5",
			respond: func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
				return sdk.RequestPermissionResponse{}, errors.New("client refused permission request")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHandoffTestHarness(t)
			h.session.proposed = tt.proposed
			h.session.current = tt.current
			h.client.respond = tt.respond

			h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("implement", ".steiner/plans/step-9", "Plan approved", ""))

			action := waitHandoffValue(t, h.actions, "dismiss action")
			assertHandoffDecision(t, action, "dismiss")
			waitHandoffTrace(t, h.trace, "handle:dismiss")
			h.bridge.wait()
			if h.bridge.busy() {
				t.Fatal("busy = true after decline, want false")
			}
			if launches := h.session.recordedLaunches(); len(launches) != 0 {
				t.Fatalf("settle calls = %+v, want none", launches)
			}
			assertNoHandoffValue(t, h.trace, "trace after decline")
		})
	}
}

func TestHandoffBridgeCancelDuringPendingRequestDeclines(t *testing.T) {
	h := newHandoffTestHarness(t)
	h.session.proposed = "claude-sonnet"
	h.session.current = "gpt-5"
	started := make(chan struct{})
	h.client.respond = func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		close(started)
		<-ctx.Done()
		return sdk.RequestPermissionResponse{}, ctx.Err()
	}

	h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("implement", ".steiner/plans/step-9", "Plan approved", ""))
	select {
	case <-started:
	case <-time.After(handoffTestTimeout):
		t.Fatal("timed out waiting for the pending permission request")
	}
	if h.bridge.busy() {
		t.Fatal("busy = true while permission request pending, want false")
	}
	h.bridge.cancel()

	action := waitHandoffValue(t, h.actions, "dismiss action")
	assertHandoffDecision(t, action, "dismiss")
	waitHandoffTrace(t, h.trace, "handle:dismiss")
	h.bridge.wait()
	if h.bridge.busy() {
		t.Fatal("busy = true after cancelled decline, want false")
	}
	if launches := h.session.recordedLaunches(); len(launches) != 0 {
		t.Fatalf("settle calls = %+v, want none", launches)
	}
	assertNoHandoffValue(t, h.trace, "trace after cancelled decline")
}

func TestHandoffBridgeBusyHeldUntilSettleCompletes(t *testing.T) {
	h := newHandoffTestHarness(t)
	h.session.proposed = "claude-sonnet"
	h.session.current = "gpt-5"
	h.client.respond = func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		return trustSelectedResponse(string(handoffAllowProposedOption)), nil
	}
	settleEntered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	releaseSettle := func() { once.Do(func() { close(release) }) }
	t.Cleanup(releaseSettle)
	h.session.settle = func(ctx context.Context, _ interactive.WorkflowHandoffLaunch) error {
		close(settleEntered)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("implement", ".steiner/plans/step-9", "Plan approved", ""))
	action := waitHandoffValue(t, h.actions, "accept action")
	assertHandoffDecision(t, action, "accept")
	waitHandoffTrace(t, h.trace, "handle:accept")
	if !h.bridge.busy() {
		t.Fatal("busy = false after accept, want true")
	}

	h.bridge.observe(output.NewStopReasonEvent(1, "workflow_handoff", nil))
	waitHandoffTrace(t, h.trace, "notify:Context cleared, starting /implement")
	waitHandoffTrace(t, h.trace, "settle")
	select {
	case <-settleEntered:
	case <-time.After(handoffTestTimeout):
		t.Fatal("timed out waiting for settlement to start")
	}
	if !h.bridge.busy() {
		t.Fatal("busy = false while settlement is running, want true")
	}
	assertNoHandoffValue(t, h.trace, "onsettled before settlement completed")

	releaseSettle()
	waitHandoffTrace(t, h.trace, "refresh")
	waitHandoffTrace(t, h.trace, "onsettled")
	h.bridge.wait()
	if h.bridge.busy() {
		t.Fatal("busy = true after settlement completed, want false")
	}
	assertNoHandoffValue(t, h.trace, "trace after settlement completed")
}

func TestHandoffBridgeSettlementFailuresClearBusy(t *testing.T) {
	tests := []struct {
		name       string
		settleErr  error
		wantNotify string
	}{
		{
			name: "typed settlement error",
			settleErr: &interactive.WorkflowHandoffError{
				Stage: interactive.WorkflowHandoffStageClear,
				Err:   errors.New("clear failed"),
			},
			wantNotify: "notify:Workflow handoff to /implement failed: workflow handoff clear: clear failed",
		},
		{
			name:       "plain settlement error",
			settleErr:  errors.New("settlement unavailable"),
			wantNotify: "notify:Workflow handoff to /implement failed: settlement unavailable",
		},
		{
			name: "accepted launch warning",
			settleErr: &interactive.WorkflowHandoffLaunchWarning{
				Cleared: true,
				Err:     errors.New("prompt queued with warnings"),
			},
			wantNotify: "notify:Workflow handoff to /implement started with warnings: workflow handoff launch accepted with warnings: prompt queued with warnings",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHandoffTestHarness(t)
			h.session.proposed = "claude-sonnet"
			h.session.current = "gpt-5"
			h.client.respond = func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
				return trustSelectedResponse(string(handoffAllowProposedOption)), nil
			}
			h.session.settle = func(context.Context, interactive.WorkflowHandoffLaunch) error {
				return tt.settleErr
			}

			h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("implement", ".steiner/plans/step-9", "Plan approved", ""))
			action := waitHandoffValue(t, h.actions, "accept action")
			assertHandoffDecision(t, action, "accept")
			waitHandoffTrace(t, h.trace, "handle:accept")
			h.bridge.observe(output.NewStopReasonEvent(1, "workflow_handoff", nil))
			waitHandoffTrace(t, h.trace, "notify:Context cleared, starting /implement")
			waitHandoffTrace(t, h.trace, "settle")
			waitHandoffTrace(t, h.trace, tt.wantNotify)
			waitHandoffTrace(t, h.trace, "refresh")
			waitHandoffTrace(t, h.trace, "onsettled")
			h.bridge.wait()
			if h.bridge.busy() {
				t.Fatal("busy = true after settlement failure, want false")
			}
			assertNoHandoffValue(t, h.trace, "trace after settlement failure")
		})
	}
}

func TestHandoffBridgeHandlesPointerPayloads(t *testing.T) {
	h := newHandoffTestHarness(t)
	h.session.proposed = "claude-sonnet"
	h.session.current = "gpt-5"
	h.client.respond = func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		return trustSelectedResponse(string(handoffAllowProposedOption)), nil
	}
	requestPayload := output.WorkflowHandoffEvent{
		Next:       " review ",
		Target:     " .steiner/plans/step-9 ",
		Message:    " ready ",
		Submission: " Review the implementation ",
	}
	h.bridge.observe(output.Event{Type: output.EventTypeWorkflowHandoffRequested, Payload: &requestPayload})

	req := waitHandoffValue(t, h.client.requests, "permission request")
	if req.ToolCall.ToolCallId != "handoff-review" {
		t.Fatalf("tool call id = %q, want handoff-review", req.ToolCall.ToolCallId)
	}
	action := waitHandoffValue(t, h.actions, "accept action")
	assertHandoffDecision(t, action, "accept")
	waitHandoffTrace(t, h.trace, "handle:accept")

	stopPayload := output.StopReasonEvent{Reason: "workflow_handoff", Turn: 1}
	h.bridge.observe(output.Event{Type: output.EventTypeStopReason, Payload: &stopPayload})
	waitHandoffTrace(t, h.trace, "notify:Context cleared, starting /review")
	waitHandoffTrace(t, h.trace, "settle")
	waitHandoffTrace(t, h.trace, "refresh")
	waitHandoffTrace(t, h.trace, "onsettled")
	h.bridge.wait()

	launches := h.session.recordedLaunches()
	want := interactive.WorkflowHandoffLaunch{
		Next:         "review",
		Target:       ".steiner/plans/step-9",
		Submission:   "Review the implementation",
		ModelAlias:   "claude-sonnet",
		SubmissionID: "acp-1",
	}
	if len(launches) != 1 || launches[0] != want {
		t.Fatalf("launches = %+v, want [%+v]", launches, want)
	}
}

func TestHandoffBridgeCancelBeforeRequestGoroutineRuns(t *testing.T) {
	h := newHandoffTestHarness(t)
	h.session.proposed = "claude-sonnet"
	h.session.current = "gpt-5"
	started := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseRequest := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseRequest)
	h.bridge.opts.beforeRequest = func() {
		close(started)
		<-release
	}
	h.client.respond = func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		<-ctx.Done()
		return sdk.RequestPermissionResponse{}, ctx.Err()
	}

	h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("implement", ".steiner/plans/step-9", "Plan approved", ""))
	select {
	case <-started:
	case <-time.After(handoffTestTimeout):
		t.Fatal("timed out waiting for the request goroutine")
	}
	h.bridge.cancel()
	releaseRequest()

	action := waitHandoffValue(t, h.actions, "dismiss action")
	assertHandoffDecision(t, action, "dismiss")
	h.bridge.wait()
	if launches := h.session.recordedLaunches(); len(launches) != 0 {
		t.Fatalf("settle calls = %+v, want none", launches)
	}
}

func TestHandoffBridgeSecondRequestWhileActiveDismisses(t *testing.T) {
	h := newHandoffTestHarness(t)
	h.session.proposed = "claude-sonnet"
	h.session.current = "gpt-5"
	firstSeen := make(chan struct{})
	h.client.respond = func(ctx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		close(firstSeen)
		<-ctx.Done()
		return sdk.RequestPermissionResponse{}, ctx.Err()
	}

	h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("implement", ".steiner/plans/step-9", "Plan approved", ""))
	select {
	case <-firstSeen:
	case <-time.After(handoffTestTimeout):
		t.Fatal("timed out waiting for the first permission request")
	}
	h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("review", ".steiner/plans/step-9", "Review", ""))

	action := waitHandoffValue(t, h.actions, "dismiss action for the second request")
	assertHandoffDecision(t, action, "dismiss")
	h.bridge.cancel()
	h.bridge.wait()
	if launches := h.session.recordedLaunches(); len(launches) != 0 {
		t.Fatalf("settle calls = %+v, want none", launches)
	}
}

func TestHandoffBridgeAcceptDispatchErrorDismisses(t *testing.T) {
	h := newHandoffTestHarness(t)
	h.session.proposed = "claude-sonnet"
	h.session.current = "gpt-5"
	h.client.respond = func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		return trustSelectedResponse(string(handoffAllowProposedOption)), nil
	}
	decisions := make(chan string, 4)
	h.bridge.opts.Handle = func(_ context.Context, action interactive.Action) error {
		submit, ok := action.(interactive.SubmitWorkflowHandoff)
		if !ok {
			return fmt.Errorf("unexpected action %T", action)
		}
		decisions <- submit.Decision
		if submit.Decision == handoffDecisionAccept {
			return errors.New("accept dispatch failed")
		}
		return nil
	}

	h.bridge.observe(output.NewWorkflowHandoffRequestedEvent("implement", ".steiner/plans/step-9", "Plan approved", ""))
	if got := waitHandoffValue(t, decisions, "accept decision"); got != handoffDecisionAccept {
		t.Fatalf("first decision = %q, want %q", got, handoffDecisionAccept)
	}
	if got := waitHandoffValue(t, decisions, "dismiss decision"); got != handoffDecisionDismiss {
		t.Fatalf("second decision = %q, want %q", got, handoffDecisionDismiss)
	}
	h.bridge.wait()
	if launches := h.session.recordedLaunches(); len(launches) != 0 {
		t.Fatalf("settle calls = %+v, want none", launches)
	}
}
