package acp

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

func raceSingleRoot(t *testing.T) string {
	t.Helper()
	root, _ := testLifecycleRoot(t)
	return mustEvalSymlinks(t, root)
}

// TestRaceTwoSessionsIsolatedBlockedApprovalWork covers D7: two independently
// live sessions with different roots, modes and MCP configurations each hold a
// real pending session/request_permission. Cancelling session A denies only A's
// approval; B's approval stays pending until it is released.
func TestRaceTwoSessionsIsolatedBlockedApprovalWork(t *testing.T) {
	isolateHome(t)
	base := t.TempDir()
	rootA := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(base, "project-a")))
	rootB := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(base, "project-b")))

	lives := make(chan *raceLive, 4)
	releaseB := newRaceGate()
	t.Cleanup(releaseB.release)

	type runStart struct {
		side string
		in   interactive.RunInput
	}
	starts := make(chan runStart, 4)
	approvalRunner := func(side string) func(*interactive.Session, context.Context, interactive.RunInput) (interactive.RunResult, error) {
		return func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, side+"-WORK", output.ChunkSourceAssistant))
			select {
			case starts <- runStart{side: side, in: in}:
			case <-ctx.Done():
				return interactive.RunResult{}, ctx.Err()
			}
			resp, err := raceRequestApproval(ctx, live, side+"-call")
			if err != nil && ctx.Err() == nil {
				return interactive.RunResult{}, err
			}
			if !resp.Allow {
				live.EventSink().Emit(output.NewStopReasonEvent(1, string(agent.StopReasonCancelled), nil))
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			}
			return promptTestCompleted(in, side+"-DONE"), nil
		}
	}
	factory := raceFactory(lives, func(spec SessionSpec) raceLiveOptions {
		if spec.ProjectRoot == rootA {
			return raceLiveOptions{
				mode:   config.ExecutionModePlan,
				runner: approvalRunner("A"),
			}
		}
		return raceLiveOptions{
			mode:   config.ExecutionModeBuild,
			runner: approvalRunner("B"),
		}
	})
	sdkClient, conn, client := raceStartConnection(t, factory)
	// A's approval waits for its cancellation; B's waits for releaseB.
	client.setPermission(func(rpcCtx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		if req.ToolCall.ToolCallId == "B-call" && releaseB.wait(rpcCtx) {
			return trustSelectedResponse("allow_once"), nil
		}
		<-rpcCtx.Done()
		return sdk.RequestPermissionResponse{}, rpcCtx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	sessA, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{
		Cwd: rootA,
		McpServers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
			Name:    "server-a",
			Url:     "http://127.0.0.1:1/server-a",
			Headers: []sdk.HttpHeader{{Name: "X-Side", Value: "a"}},
		}}},
	})
	if err != nil {
		t.Fatalf("NewSession(A) error = %v", err)
	}
	sessB, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{
		Cwd: rootB,
		McpServers: []sdk.McpServer{{Stdio: &sdk.McpServerStdio{
			Name:    "server-b",
			Command: "/nonexistent/race-mcp-b",
			Args:    []string{"--side", "b"},
		}}},
	})
	if err != nil {
		t.Fatalf("NewSession(B) error = %v", err)
	}

	promptA := raceStartPrompt(ctx, sdkClient, sessA.SessionId, "SESSIONAPROMPT")
	liveA := awaitPromptValue(t, lives, "session A live build")
	startA := awaitPromptValue(t, starts, "session A run start")
	if startA.side != "A" {
		t.Fatalf("first run side = %q, want A", startA.side)
	}
	if got := promptTestLastUserMessage(startA.in.Conversation).Content; !strings.Contains(got, "SESSIONAPROMPT") {
		t.Errorf("session A runner prompt = %q", got)
	}

	promptB := raceStartPrompt(ctx, sdkClient, sessB.SessionId, "SESSIONBPROMPT")
	liveB := awaitPromptValue(t, lives, "session B live build")
	startB := awaitPromptValue(t, starts, "session B run start")
	if startB.side != "B" {
		t.Fatalf("second run side = %q, want B", startB.side)
	}
	if got := promptTestLastUserMessage(startB.in.Conversation).Content; !strings.Contains(got, "SESSIONBPROMPT") {
		t.Errorf("session B runner prompt = %q", got)
	}

	if liveA.live == liveB.live || liveA.host == liveB.host {
		t.Fatal("sessions share a live interactive session or host")
	}
	if liveA.live.ProjectRoot() != rootA || liveB.live.ProjectRoot() != rootB {
		t.Fatalf("live roots = (%q, %q), want (%q, %q)",
			liveA.live.ProjectRoot(), liveB.live.ProjectRoot(), rootA, rootB)
	}
	if liveA.live.Mode() != config.ExecutionModePlan || liveB.live.Mode() != config.ExecutionModeBuild {
		t.Fatalf("live modes = (%q, %q), want (%q, %q)",
			liveA.live.Mode(), liveB.live.Mode(), config.ExecutionModePlan, config.ExecutionModeBuild)
	}
	if got := factory.callCount(); got != 2 {
		t.Fatalf("factory build calls = %d, want 2", got)
	}
	seen := map[string]bool{}
	for i := range factory.callCount() {
		spec := factory.specAt(i)
		switch spec.ProjectRoot {
		case rootA:
			seen["A"] = true
			if len(spec.MCPServers) != 1 {
				t.Fatalf("session A MCP servers = %+v, want one", spec.MCPServers)
			}
			srv, ok := spec.MCPServers["server-a"]
			if !ok || srv.Transport != "http" || srv.URL != "http://127.0.0.1:1/server-a" || srv.Headers["X-Side"] != "a" {
				t.Fatalf("session A MCP server = %+v", srv)
			}
			if _, leaked := spec.MCPServers["server-b"]; leaked {
				t.Fatal("session B MCP server leaked into session A spec")
			}
		case rootB:
			seen["B"] = true
			if len(spec.MCPServers) != 1 {
				t.Fatalf("session B MCP servers = %+v, want one", spec.MCPServers)
			}
			srv, ok := spec.MCPServers["server-b"]
			if !ok || srv.Transport != "stdio" || srv.Command != "/nonexistent/race-mcp-b" || !slices.Equal(srv.Args, []string{"--side", "b"}) {
				t.Fatalf("session B MCP server = %+v", srv)
			}
			if _, leaked := spec.MCPServers["server-a"]; leaked {
				t.Fatal("session A MCP server leaked into session B spec")
			}
		default:
			t.Fatalf("unexpected project root %q", spec.ProjectRoot)
		}
	}
	if !seen["A"] || !seen["B"] {
		t.Fatalf("factory specs seen = %v, want both sessions", seen)
	}

	protoA := raceLookupProtocol(t, conn, sessA.SessionId)
	protoB := raceLookupProtocol(t, conn, sessB.SessionId)
	liveA.tap.waitEvent(t, "session A update", raceAssistantChunk("A-WORK"))
	liveB.tap.waitEvent(t, "session B update", raceAssistantChunk("B-WORK"))
	raceFlush(t, protoA)
	raceFlush(t, protoB)
	raceRequireUpdates(t, client.waitAgentChunks(t, sessA.SessionId, 1), sessA.SessionId, "A-WORK")
	raceRequireUpdates(t, client.waitAgentChunks(t, sessB.SessionId, 1), sessB.SessionId, "B-WORK")
	raceRequirePending(t, promptA, "session A prompt while blocked")
	raceRequirePending(t, promptB, "session B prompt while blocked")
	pending := map[sdk.SessionId]string{}
	for _, req := range client.waitPermissionRequests(t, 2) {
		pending[req.SessionId] = string(req.ToolCall.ToolCallId)
	}
	if pending[sessA.SessionId] != "A-call" || pending[sessB.SessionId] != "B-call" {
		t.Fatalf("pending permission requests = %v, want A-call on session A and B-call on session B", pending)
	}

	if err := sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: sessA.SessionId}); err != nil {
		t.Fatalf("Cancel(A) error = %v", err)
	}
	raceRequirePromptStopped(t, promptA, "session A prompt after cancel", sdk.StopReasonCancelled)
	raceRequirePending(t, promptB, "session B prompt after A cancel")
	snapB := raceOwnershipSnapshot(protoB)
	if snapB.ownerID == "" || snapB.cancelled || !snapB.acked {
		t.Fatalf("session B owner after A cancel = %+v, want live acked owner", snapB)
	}

	releaseB.release()
	raceRequirePromptStopped(t, promptB, "session B prompt after release", sdk.StopReasonEndTurn)

	if got := raceAcceptanceSummary(liveA.tap); !slices.Equal(got, []string{"user_input:acp-1:SESSIONAPROMPT"}) {
		t.Fatalf("session A acceptances = %v", got)
	}
	if got := raceAcceptanceSummary(liveB.tap); !slices.Equal(got, []string{"user_input:acp-1:SESSIONBPROMPT"}) {
		t.Fatalf("session B acceptances = %v", got)
	}
	convA := liveA.live.Conversation()
	convB := liveB.live.Conversation()
	if raceCountInConversation(convA, "SESSIONAPROMPT") != 1 || raceCountInConversation(convA, "SESSIONBPROMPT") != 0 {
		t.Errorf("session A conversation crossed sessions: %+v", convA)
	}
	if raceCountInConversation(convB, "SESSIONBPROMPT") != 1 || raceCountInConversation(convB, "SESSIONAPROMPT") != 0 {
		t.Errorf("session B conversation crossed sessions: %+v", convB)
	}

	for _, id := range []sdk.SessionId{sessA.SessionId, sessB.SessionId} {
		if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: id}); err != nil {
			t.Fatalf("CloseSession(%q) error = %v", id, err)
		}
	}
	raceWaitSinkDone(t, protoA)
	raceWaitSinkDone(t, protoB)
	if liveA.host.closes.Load() != 1 || liveB.host.closes.Load() != 1 {
		t.Errorf("host closes = (%d, %d), want (1, 1)", liveA.host.closes.Load(), liveB.host.closes.Load())
	}
	raceRequireRegistryDetached(t, conn, sessA.SessionId)
	raceRequireRegistryDetached(t, conn, sessB.SessionId)
}

// TestRaceResultArrivalVersusIncomingPrompt covers D7: the first prompt's result
// arrival races an incoming prompt. The second prompt goes directly through the
// connection handler because the SDK cancels a session's previous prompt
// request context when a second session/prompt starts; overlapping prompts are
// undefined in ACP v1. Whichever side wins, the first owner settles end_turn,
// the second prompt is submitted once with its own exact submission ID, and the
// session update order stays deterministic.
func TestRaceResultArrivalVersusIncomingPrompt(t *testing.T) {
	root := raceSingleRoot(t)
	lives := make(chan *raceLive, 2)
	var calls atomic.Int32
	type runStart struct {
		call int
		in   interactive.RunInput
	}
	runStarts := make(chan runStart, 4)
	releaseFirst := newRaceGate()
	releaseSecond := newRaceGate()
	t.Cleanup(releaseFirst.release)
	t.Cleanup(releaseSecond.release)

	factory := raceFactory(lives, func(SessionSpec) raceLiveOptions {
		return raceLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			call := int(calls.Add(1))
			switch call {
			case 1:
				live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "first-work", output.ChunkSourceAssistant))
				select {
				case runStarts <- runStart{call: 1, in: in}:
				case <-ctx.Done():
					return interactive.RunResult{}, ctx.Err()
				}
				if releaseFirst.wait(ctx) {
					return promptTestCompleted(in, "first-done"), nil
				}
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			case 2:
				live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "second-work", output.ChunkSourceAssistant))
				select {
				case runStarts <- runStart{call: 2, in: in}:
				case <-ctx.Done():
					return interactive.RunResult{}, ctx.Err()
				}
				if releaseSecond.wait(ctx) {
					return promptTestCompleted(in, "second-done"), nil
				}
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			default:
				return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
			}
		}}
	})
	sdkClient, conn, client := raceStartConnection(t, factory)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sessionID := resp.SessionId
	firstCtx, cancelFirst := context.WithTimeout(context.Background(), testTimeout)
	defer cancelFirst()
	firstCh := raceStartPrompt(firstCtx, sdkClient, sessionID, "FIRSTPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	start1 := awaitPromptValue(t, runStarts, "first run start")
	if start1.call != 1 || !strings.Contains(promptTestLastUserMessage(start1.in.Conversation).Content, "FIRSTPROMPT") {
		t.Fatalf("first run input = %+v", start1.in.Conversation)
	}
	proto := raceLookupProtocol(t, conn, sessionID)
	live.tap.waitEvent(t, "first ack", func(ev output.Event) bool {
		p, ok := ev.Payload.(output.UserInputEvent)
		return ok && p.SubmissionID == "acp-1"
	})
	raceFlush(t, proto)
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "acp-1" || !snap.acked {
		t.Fatalf("first owner = %+v, want acked acp-1", snap)
	}

	start := make(chan struct{})
	go func() {
		<-start
		releaseFirst.release()
	}()
	secondCtx, cancelSecond := context.WithTimeout(context.Background(), testTimeout)
	defer cancelSecond()
	secondCh := make(chan racePromptResult, 1)
	go func() {
		<-start
		resp, err := conn.Prompt(secondCtx, sdk.PromptRequest{
			SessionId: sessionID,
			Prompt:    []sdk.ContentBlock{sdk.TextBlock("SECONDPROMPT")},
		})
		secondCh <- racePromptResult{resp: resp, err: err}
	}()
	close(start)

	start2 := awaitPromptValue(t, runStarts, "second run start")
	if start2.call != 2 {
		t.Fatalf("second run call = %d, want 2", start2.call)
	}
	lastSecond := promptTestLastUserMessage(start2.in.Conversation).Content
	if !strings.Contains(lastSecond, "SECONDPROMPT") || strings.Contains(lastSecond, "FIRSTPROMPT") {
		t.Errorf("second run user message = %q, want only SECONDPROMPT", lastSecond)
	}
	live.tap.waitEvent(t, "second update", raceAssistantChunk("second-work"))
	raceFlush(t, proto)
	raceRequireUpdates(t, client.waitAgentChunks(t, sessionID, 2), sessionID, "first-work", "second-work")

	releaseSecond.release()
	raceRequirePromptStopped(t, firstCh, "first prompt", sdk.StopReasonEndTurn)
	raceRequirePromptStopped(t, secondCh, "second prompt", sdk.StopReasonEndTurn)

	wantAcceptances := []string{
		"user_input:acp-1:FIRSTPROMPT",
		"user_input:acp-2:SECONDPROMPT",
	}
	if got := raceAcceptanceSummary(live.tap); !slices.Equal(got, wantAcceptances) {
		t.Fatalf("acceptances = %v, want %v", got, wantAcceptances)
	}
	conv := live.live.Conversation()
	if got := raceCountInConversation(conv, "FIRSTPROMPT"); got != 1 {
		t.Errorf("FIRSTPROMPT occurrences = %d, want 1", got)
	}
	if got := raceCountInConversation(conv, "SECONDPROMPT"); got != 1 {
		t.Errorf("SECONDPROMPT occurrences = %d, want 1", got)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("run calls = %d, want 2", got)
	}

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sessionID}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceWaitSinkDone(t, proto)
	if live.host.closes.Load() != 1 {
		t.Errorf("host closes = %d, want 1", live.host.closes.Load())
	}
}

// TestRaceAutonomousSteerStaleIdleBeforeAck covers D7: an incoming prompt during
// an autonomous run becomes the owner through steering, and a stale idle event
// reaches the ownership observer before the steer's exact acknowledgement. The
// stale idle must not settle the owner; only the matching acp-2 steer ack and
// the following idle settle it end_turn.
func TestRaceAutonomousSteerStaleIdleBeforeAck(t *testing.T) {
	root := raceSingleRoot(t)
	lives := make(chan *raceLive, 2)
	history := newRaceHistory()
	var calls atomic.Int32
	run1Started := make(chan struct{}, 1)
	run2Started := make(chan struct{}, 1)
	drainNow := newRaceGate()
	t.Cleanup(drainNow.release)

	factory := raceFactory(lives, func(SessionSpec) raceLiveOptions {
		return raceLiveOptions{
			history: history,
			runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
				switch call := int(calls.Add(1)); call {
				case 1:
					return promptTestCompleted(in, "WARMUPDONE"), nil
				case 2:
					live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "autonomous-one", output.ChunkSourceAssistant))
					run1Started <- struct{}{}
					return promptTestCompleted(in, "AUTOONEDONE"), nil
				case 3:
					live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "autonomous-two", output.ChunkSourceAssistant))
					run2Started <- struct{}{}
					select {
					case <-drainNow.ch:
					case <-ctx.Done():
						return interactive.RunResult{}, ctx.Err()
					}
					drain := in.DrainInbox()
					conv := append([]agent.Message(nil), in.Conversation...)
					if drain.Message != nil {
						conv = append(conv, *drain.Message)
					}
					live.EventSink().Emit(output.NewSteerReceivedEventWithSubmissions(drain.UserText, nil, drain.SubmissionIDs))
					return interactive.RunResult{Conversation: conv, StopReason: agent.StopReasonComplete}, nil
				default:
					return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
				}
			},
		}
	})
	sdkClient, conn, client := raceStartConnection(t, factory)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sessionID := resp.SessionId
	warmCh := raceStartPrompt(ctx, sdkClient, sessionID, "WARMUPPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	completionSink := awaitPromptValue(t, live.completions, "completion sink")
	raceRequirePromptStopped(t, warmCh, "warmup prompt", sdk.StopReasonEndTurn)
	proto := raceLookupProtocol(t, conn, sessionID)

	live.tap.holdNext(raceStateEvent("idle"))
	completionSink.DeliverCompletions([]agent.SubAgentCompletion{{
		Seq: 1, AgentID: "child-one", AgentType: "general", Status: "completed",
		ObjectivePreview: "auto one", Body: `{"result":"AUTOONEBODY"}`,
	}})
	awaitPromptValue(t, run1Started, "autonomous run one start")
	heldIdle := awaitPromptValue(t, live.tap.held, "held stale idle")
	payload, ok := raceConversationState(heldIdle)
	if !ok || payload.State != "idle" {
		t.Fatalf("held event = %+v, want idle state", heldIdle)
	}

	completionSink.DeliverCompletions([]agent.SubAgentCompletion{{
		Seq: 2, AgentID: "child-two", AgentType: "general", Status: "completed",
		ObjectivePreview: "auto two", Body: `{"result":"AUTOTWOBODY"}`,
	}})
	awaitPromptValue(t, run2Started, "autonomous run two start")
	raceFlush(t, proto)

	steerCh := raceStartPrompt(ctx, sdkClient, sessionID, "STEERPROMPT")
	history.waitRecorded(t, "STEERPROMPT")
	queued := live.live.ActiveRunController().SteerQueue().Snapshot()
	if len(queued) != 1 || queued[0].ID != "acp-2" || queued[0].Text != "STEERPROMPT" {
		t.Fatalf("queued steers = %+v, want exact acp-2 STEERPROMPT", queued)
	}
	snap := raceOwnershipSnapshot(proto)
	if snap.ownerID != "acp-2" || snap.acked || snap.cancelled {
		t.Fatalf("owner after steer admission = %+v, want unacked acp-2", snap)
	}
	raceRequirePending(t, steerCh, "steer prompt before stale idle")

	live.tap.releaseHeld(heldIdle)
	raceFlush(t, proto)
	raceRequirePending(t, steerCh, "steer prompt after stale idle")
	snap = raceOwnershipSnapshot(proto)
	if snap.ownerID != "acp-2" || snap.acked || snap.cancelled {
		t.Fatalf("owner after stale idle = %+v, want still unacked acp-2", snap)
	}
	if queued := live.live.ActiveRunController().SteerQueue().Snapshot(); len(queued) != 1 || queued[0].ID != "acp-2" {
		t.Fatalf("steer queue after stale idle = %+v, want unrepeated acp-2", queued)
	}

	drainNow.release()
	raceRequirePromptStopped(t, steerCh, "steer prompt", sdk.StopReasonEndTurn)
	raceFlush(t, proto)
	if !live.live.WaitRuns(ctx) {
		t.Fatal("interactive run did not reach idle after steer response")
	}

	raceRequireUpdates(t, client.waitAgentChunks(t, sessionID, 2), sessionID, "autonomous-one", "autonomous-two")
	wantAcceptances := []string{
		"user_input:acp-1:WARMUPPROMPT",
		"steer_received:acp-2:STEERPROMPT",
	}
	if got := raceAcceptanceSummary(live.tap); !slices.Equal(got, wantAcceptances) {
		t.Fatalf("acceptances = %v, want %v", got, wantAcceptances)
	}
	if queued := live.live.ActiveRunController().SteerQueue().Len(); queued != 0 {
		t.Errorf("steer queue length = %d, want 0", queued)
	}
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "" {
		t.Errorf("owner after settlement = %+v, want nil", snap)
	}
	conv := live.live.Conversation()
	if got := raceCountInConversation(conv, "STEERPROMPT"); got != 1 {
		t.Errorf("STEERPROMPT occurrences = %d, want 1", got)
	}
	if got := raceCountInConversation(conv, "AUTOONEBODY"); got != 1 {
		t.Errorf("AUTOONEBODY occurrences = %d, want 1", got)
	}
	if got := raceCountInConversation(conv, "AUTOTWOBODY"); got != 1 {
		t.Errorf("AUTOTWOBODY occurrences = %d, want 1", got)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("run calls = %d, want 3", got)
	}

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sessionID}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceWaitSinkDone(t, proto)
	if live.host.closes.Load() != 1 {
		t.Errorf("host closes = %d, want 1", live.host.closes.Load())
	}
}

// TestRaceCancelBlockedApprovalInAutonomousRun covers D7: cancel interrupts a
// real pending session/request_permission inside an autonomous run that has no
// prompt owner. The cancelled RPC denies the approval and the run stops.
func TestRaceCancelBlockedApprovalInAutonomousRun(t *testing.T) {
	root := raceSingleRoot(t)
	lives := make(chan *raceLive, 2)
	var calls atomic.Int32
	approvalStarted := make(chan struct{}, 1)
	approvalInterrupted := make(chan struct{}, 1)
	postCancelStarted := make(chan struct{}, 1)

	factory := raceFactory(lives, func(SessionSpec) raceLiveOptions {
		return raceLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			switch call := int(calls.Add(1)); call {
			case 1:
				return promptTestCompleted(in, "WARMUPDONE"), nil
			case 2:
				live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "autonomous-approval-work", output.ChunkSourceAssistant))
				approvalStarted <- struct{}{}
				if _, err := raceRequestApproval(ctx, live, "call-autonomous"); err != nil && ctx.Err() == nil {
					return interactive.RunResult{}, err
				}
				approvalInterrupted <- struct{}{}
				live.EventSink().Emit(output.NewStopReasonEvent(1, string(agent.StopReasonCancelled), nil))
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			case 3:
				live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "post-cancel-work", output.ChunkSourceAssistant))
				postCancelStarted <- struct{}{}
				return promptTestCompleted(in, "POSTCANCELDONE"), nil
			default:
				return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
			}
		}}
	})
	sdkClient, conn, client := raceStartConnection(t, factory)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sessionID := resp.SessionId
	warmCh := raceStartPrompt(ctx, sdkClient, sessionID, "WARMUPPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	completionSink := awaitPromptValue(t, live.completions, "completion sink")
	raceRequirePromptStopped(t, warmCh, "warmup prompt", sdk.StopReasonEndTurn)
	proto := raceLookupProtocol(t, conn, sessionID)
	// The RPC ends only through Cancel, whose cancelled context denies it.
	client.setPermission(func(rpcCtx context.Context, _ sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
		<-rpcCtx.Done()
		return sdk.RequestPermissionResponse{}, rpcCtx.Err()
	})

	completionSink.DeliverCompletions([]agent.SubAgentCompletion{{
		Seq: 1, AgentID: "child-approval", AgentType: "general", Status: "completed",
		ObjectivePreview: "approval wait", Body: `{"result":"AUTONOMOUSAPPROVALBODY"}`,
	}})
	awaitPromptValue(t, approvalStarted, "autonomous approval wait")
	raceFlush(t, proto)
	snap := raceOwnershipSnapshot(proto)
	if snap.ownerID != "" {
		t.Fatalf("ownership after autonomous start = %+v, want no owner", snap)
	}
	if snap.view != viewGenerating {
		t.Fatalf("ownership view after autonomous start = %q, want %q", snap.view, viewGenerating)
	}

	pending := client.waitPermissionRequests(t, 1)
	if pending[0].SessionId != sessionID || pending[0].ToolCall.ToolCallId != "call-autonomous" {
		t.Fatalf("pending permission request = %+v, want call-autonomous on %q", pending[0], sessionID)
	}
	mark := live.tap.mark()
	if err := sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: sessionID}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	awaitPromptValue(t, approvalInterrupted, "approval-like wait interruption")
	live.tap.waitEventAfter(t, mark, "denied autonomous approval", func(ev output.Event) bool {
		p, ok := ev.Payload.(output.ApprovalEvent)
		return ok && ev.Type == output.EventTypeApprovalDenied && p.CallID == "call-autonomous"
	})
	live.tap.waitEventAfter(t, mark, "idle after autonomous cancel", raceStateEvent("idle"))
	raceFlush(t, proto)
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "" {
		t.Fatalf("ownership after autonomous cancel = %+v, want no owner", snap)
	}

	postCh := raceStartPrompt(ctx, sdkClient, sessionID, "POSTCANCELPROMPT")
	awaitPromptValue(t, postCancelStarted, "post-cancel run start")
	raceRequirePromptStopped(t, postCh, "post-cancel prompt", sdk.StopReasonEndTurn)
	raceFlush(t, proto)

	raceRequireUpdates(t, client.waitAgentChunks(t, sessionID, 2), sessionID, "autonomous-approval-work", "post-cancel-work")
	wantAcceptances := []string{
		"user_input:acp-1:WARMUPPROMPT",
		"user_input:acp-2:POSTCANCELPROMPT",
	}
	if got := raceAcceptanceSummary(live.tap); !slices.Equal(got, wantAcceptances) {
		t.Fatalf("acceptances = %v, want %v", got, wantAcceptances)
	}
	conv := live.live.Conversation()
	if got := raceCountInConversation(conv, "AUTONOMOUSAPPROVALBODY"); got != 1 {
		t.Errorf("autonomous completion occurrences = %d, want 1", got)
	}
	if got := raceCountInConversation(conv, "POSTCANCELPROMPT"); got != 1 {
		t.Errorf("POSTCANCELPROMPT occurrences = %d, want 1", got)
	}
	if got := calls.Load(); got != 3 {
		t.Errorf("run calls = %d, want 3", got)
	}

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sessionID}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceWaitSinkDone(t, proto)
	if live.host.closes.Load() != 1 {
		t.Errorf("host closes = %d, want 1", live.host.closes.Load())
	}
}

// TestRaceGroupedCompletionsHeldAfterCancel covers D7: cancelling a foreground
// owner interrupts its blocked run and returns cancelled; grouped background
// completions that arrive while the cancelled run unwinds stay held in the
// waiting state and are delivered exactly once with the next prompt.
func TestRaceGroupedCompletionsHeldAfterCancel(t *testing.T) {
	root := raceSingleRoot(t)
	lives := make(chan *raceLive, 2)
	var calls atomic.Int32
	run1Started := make(chan struct{}, 1)
	cancelSeen := make(chan struct{}, 1)
	allowExit := newRaceGate()
	t.Cleanup(allowExit.release)
	run2Inputs := make(chan interactive.RunInput, 1)

	factory := raceFactory(lives, func(SessionSpec) raceLiveOptions {
		return raceLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			switch call := int(calls.Add(1)); call {
			case 1:
				live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "cancel-me-work", output.ChunkSourceAssistant))
				run1Started <- struct{}{}
				<-ctx.Done()
				cancelSeen <- struct{}{}
				<-allowExit.ch
				live.EventSink().Emit(output.NewStopReasonEvent(1, string(agent.StopReasonCancelled), nil))
				return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
			case 2:
				live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "after-grouped-work", output.ChunkSourceAssistant))
				run2Inputs <- in
				return promptTestCompleted(in, "AFTERGROUPEDDONE"), nil
			default:
				return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
			}
		}}
	})
	sdkClient, conn, client := raceStartConnection(t, factory)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sessionID := resp.SessionId
	firstCtx, cancelFirst := context.WithTimeout(context.Background(), testTimeout)
	defer cancelFirst()
	firstCh := raceStartPrompt(firstCtx, sdkClient, sessionID, "CANCELMEPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	completionSink := awaitPromptValue(t, live.completions, "completion sink")
	awaitPromptValue(t, run1Started, "cancelled run start")
	proto := raceLookupProtocol(t, conn, sessionID)
	live.tap.waitEvent(t, "first ack", func(ev output.Event) bool {
		p, ok := ev.Payload.(output.UserInputEvent)
		return ok && p.SubmissionID == "acp-1"
	})
	raceFlush(t, proto)
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "acp-1" || !snap.acked || snap.cancelled {
		t.Fatalf("first owner = %+v, want live acked acp-1", snap)
	}

	if err := sdkClient.Cancel(ctx, sdk.CancelNotification{SessionId: sessionID}); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	awaitPromptValue(t, cancelSeen, "blocked run cancellation")
	completionSink.DeliverCompletions([]agent.SubAgentCompletion{
		{
			Seq: 1, AgentID: "child-alpha", AgentType: "general", Status: "completed",
			ObjectivePreview: "group alpha", Body: `{"result":"ALPHABODY"}`,
		},
		{
			Seq: 2, AgentID: "child-beta", AgentType: "general", Status: "completed",
			ObjectivePreview: "group beta", Body: `{"result":"BETABODY"}`,
		},
	})
	allowExit.release()
	raceRequirePromptStopped(t, firstCh, "cancelled foreground prompt", sdk.StopReasonCancelled)

	waitingEv := live.tap.waitEvent(t, "waiting state with held completions", raceStateEvent("waiting"))
	waiting, ok := raceConversationState(waitingEv)
	if !ok || !waiting.Held {
		t.Fatalf("waiting state = %+v, want held", waiting)
	}
	raceFlush(t, proto)
	if got := calls.Load(); got != 1 {
		t.Fatalf("run calls with held completions = %d, want 1", got)
	}
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "" {
		t.Fatalf("ownership after cancelled settlement = %+v, want no owner", snap)
	}
	before := live.live.Conversation()
	if raceCountInConversation(before, "ALPHABODY") != 0 || raceCountInConversation(before, "BETABODY") != 0 {
		t.Fatalf("held completions entered the conversation before the next prompt: %+v", before)
	}

	secondCh := raceStartPrompt(ctx, sdkClient, sessionID, "AFTERGROUPEDPROMPT")
	run2In := awaitPromptValue(t, run2Inputs, "next prompt run start")
	conv := run2In.Conversation
	for _, token := range []string{"ALPHABODY", "BETABODY", "AFTERGROUPEDPROMPT", "CANCELMEPROMPT"} {
		if got := raceCountInConversation(conv, token); got != 1 {
			t.Errorf("%s occurrences in next run conversation = %d, want 1", token, got)
		}
	}
	delivery := raceMessageContaining(conv, "AFTERGROUPEDPROMPT")
	alphaIdx := strings.Index(delivery, "ALPHABODY")
	betaIdx := strings.Index(delivery, "BETABODY")
	promptIdx := strings.Index(delivery, "AFTERGROUPEDPROMPT")
	if alphaIdx < 0 || betaIdx < 0 || promptIdx < 0 || alphaIdx >= betaIdx || betaIdx >= promptIdx {
		t.Errorf("delivery order alpha=%d beta=%d prompt=%d in %q", alphaIdx, betaIdx, promptIdx, delivery)
	}
	raceRequirePromptStopped(t, secondCh, "next prompt after held completions", sdk.StopReasonEndTurn)
	raceFlush(t, proto)

	raceRequireUpdates(t, client.waitAgentChunks(t, sessionID, 2), sessionID, "cancel-me-work", "after-grouped-work")
	wantAcceptances := []string{
		"user_input:acp-1:CANCELMEPROMPT",
		"user_input:acp-2:AFTERGROUPEDPROMPT",
	}
	if got := raceAcceptanceSummary(live.tap); !slices.Equal(got, wantAcceptances) {
		t.Fatalf("acceptances = %v, want %v", got, wantAcceptances)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("run calls after next prompt = %d, want 2", got)
	}

	if _, err := sdkClient.CloseSession(ctx, sdk.CloseSessionRequest{SessionId: sessionID}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceWaitSinkDone(t, proto)
	if live.host.closes.Load() != 1 {
		t.Errorf("host closes = %d, want 1", live.host.closes.Load())
	}
}

// TestRaceCloseSessionWithLiveBackgroundWork covers D7: closing a session while
// a live run and an undelivered background completion are in flight cancels the
// owner, stops the runner, settles the completion without starting another run,
// drains the update sink and retires the host and registry entry.
func TestRaceCloseSessionWithLiveBackgroundWork(t *testing.T) {
	root := raceSingleRoot(t)
	lives := make(chan *raceLive, 2)
	var calls atomic.Int32
	runStarted := make(chan struct{}, 1)
	runCanceled := make(chan struct{}, 1)

	factory := raceFactory(lives, func(SessionSpec) raceLiveOptions {
		return raceLiveOptions{runner: func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			call := int(calls.Add(1))
			if call != 1 {
				return interactive.RunResult{}, fmt.Errorf("unexpected run call %d", call)
			}
			live.EventSink().Emit(output.NewAssistantChunkEventWithSource(1, "close-live-work", output.ChunkSourceAssistant))
			runStarted <- struct{}{}
			<-ctx.Done()
			runCanceled <- struct{}{}
			live.EventSink().Emit(output.NewStopReasonEvent(1, string(agent.StopReasonCancelled), nil))
			return interactive.RunResult{Conversation: in.Conversation, StopReason: agent.StopReasonCancelled}, nil
		}}
	})
	sdkClient, conn, client := raceStartConnection(t, factory)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	sessionID := resp.SessionId
	promptCh := raceStartPrompt(ctx, sdkClient, sessionID, "CLOSELIVEPROMPT")
	live := awaitPromptValue(t, lives, "live build")
	completionSink := awaitPromptValue(t, live.completions, "completion sink")
	awaitPromptValue(t, runStarted, "live run start")
	proto := raceLookupProtocol(t, conn, sessionID)
	live.tap.waitEvent(t, "close owner ack", func(ev output.Event) bool {
		p, ok := ev.Payload.(output.UserInputEvent)
		return ok && p.SubmissionID == "acp-1"
	})
	raceFlush(t, proto)
	if snap := raceOwnershipSnapshot(proto); snap.ownerID != "acp-1" || !snap.acked {
		t.Fatalf("owner before close = %+v, want acked acp-1", snap)
	}

	completionSink.DeliverCompletions([]agent.SubAgentCompletion{{
		Seq: 1, AgentID: "child-pending", AgentType: "general", Status: "completed",
		ObjectivePreview: "pending close work", Body: `{"result":"PENDINGCLOSEBODY"}`,
	}})
	live.tap.waitEvent(t, "close live update", raceAssistantChunk("close-live-work"))
	raceFlush(t, proto)
	raceRequireUpdates(t, client.waitAgentChunks(t, sessionID, 1), sessionID, "close-live-work")

	closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
	defer cancelClose()
	if _, err := sdkClient.CloseSession(closeCtx, sdk.CloseSessionRequest{SessionId: sessionID}); err != nil {
		t.Fatalf("CloseSession() error = %v", err)
	}
	raceRequirePromptStopped(t, promptCh, "prompt during close", sdk.StopReasonCancelled)
	awaitPromptValue(t, runCanceled, "live run cancellation during close")
	raceWaitSinkDone(t, proto)
	if live.host.closes.Load() != 1 {
		t.Errorf("host closes = %d, want 1", live.host.closes.Load())
	}
	raceRequireRegistryDetached(t, conn, sessionID)
	conv := live.live.Conversation()
	if got := raceCountInConversation(conv, "PENDINGCLOSEBODY"); got != 1 {
		t.Errorf("pending completion occurrences after close = %d, want 1", got)
	}
	if got := raceCountInConversation(conv, "CLOSELIVEPROMPT"); got != 1 {
		t.Errorf("CLOSELIVEPROMPT occurrences = %d, want 1", got)
	}

	completionSink.DeliverCompletions([]agent.SubAgentCompletion{{
		Seq: 2, AgentID: "child-late", AgentType: "general", Status: "completed",
		ObjectivePreview: "late close work", Body: `{"result":"LATECLOSEBODY"}`,
	}})
	if got := calls.Load(); got != 1 {
		t.Errorf("run calls after late completion = %d, want 1", got)
	}
	if got := raceCountInConversation(live.live.Conversation(), "LATECLOSEBODY"); got != 0 {
		t.Errorf("late completion entered a closed conversation %d times", got)
	}
}
