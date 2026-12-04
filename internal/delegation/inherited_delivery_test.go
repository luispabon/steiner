package delegation

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

// deliveredRun builds one delivered complete run for a source record.
func deliveredRun(seq uint64, message, output string) agent.SubAgentRun {
	return agent.SubAgentRun{Seq: seq, Message: message, Status: agent.SubAgentOutputComplete, Output: output}
}

// runKey labels one delivered run by sequence and status.
func runKey(seq uint64, status string) inheritedRunKey {
	return inheritedRunKey{seq: seq, status: status}
}

// sourceRecordWithRuns builds a source record whose mirror matches its latest
// run, the shape the supervisor's publish path leaves behind.
func sourceRecordWithRuns(id string, runs ...agent.SubAgentRun) agent.SubAgentOutput {
	record := agent.SubAgentOutput{AgentID: id, AgentType: "explore", Objective: "locate the parser", Status: string(StatusComplete)}
	if len(runs) == 0 {
		record.Output = "first source answer"
		return record
	}
	record.Runs = runs
	record.Output = runs[len(runs)-1].Output
	return record
}

// heldCursor builds a recipient cursor from the runs delivered per source.
func heldCursor(entries map[string][]inheritedRunKey) inheritedCursor {
	cursor := make(inheritedCursor, len(entries))
	for id, keys := range entries {
		runs := make(map[inheritedRunKey]struct{}, len(keys))
		for _, key := range keys {
			runs[key] = struct{}{}
		}
		cursor[id] = inheritedSeen{runs: runs}
	}
	return cursor
}

func TestRenderInheritedDeliveryFirstReferenceMatchesFullRender(t *testing.T) {
	records := []agent.SubAgentOutput{
		sourceRecordWithRuns("dest-9"),
		sourceRecordWithRuns("src-1", deliveredRun(1, "", "answer one"), deliveredRun(2, "keep going", "answer two")),
	}
	blocks, delivered := renderInheritedDeliveryBlocks(records, nil)
	for i, record := range records {
		if blocks[i] != renderInheritedBlock(record) {
			t.Fatalf("block %d changed on a first reference:\n%s\nwant:\n%s", i, blocks[i], renderInheritedBlock(record))
		}
		if want := seenFromRecord(record); !reflect.DeepEqual(delivered[record.AgentID], want) {
			t.Fatalf("delivered[%s] = %+v, want %+v", record.AgentID, delivered[record.AgentID], want)
		}
	}
}

func TestRenderInheritedDeliveryOnlyNewRuns(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"), deliveredRun(2, "dig deeper", "second source answer"))
	cursor := heldCursor(map[string][]inheritedRunKey{"src-1": {runKey(1, agent.SubAgentOutputComplete)}})

	blocks, delivered := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
	block := blocks[0]
	if !strings.Contains(block, "run 2 (complete)") || !strings.Contains(block, "second source answer") {
		t.Fatalf("delta block is missing the new run:\n%s", block)
	}
	if strings.Contains(block, "run 1 (") || strings.Contains(block, "first source answer") {
		t.Fatalf("delta block repeated already delivered material:\n%s", block)
	}
	if !strings.Contains(block, inheritedDeltaMarker) {
		t.Fatalf("delta block is missing the continuation marker:\n%s", block)
	}
	if !strings.Contains(block, inheritedUntrustedNote) {
		t.Fatalf("delta block with a new request is missing the untrusted-history note:\n%s", block)
	}
	if _, ok := delivered["src-1"].runs[runKey(2, agent.SubAgentOutputComplete)]; !ok {
		t.Fatalf("delivered runs = %v, want the new run 2", delivered["src-1"].runs)
	}
	if _, ok := delivered["src-1"].runs[runKey(1, agent.SubAgentOutputComplete)]; ok {
		t.Fatalf("delivered runs = %v, want only run 2", delivered["src-1"].runs)
	}
}

func TestRenderInheritedDeliveryStub(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	cursor := heldCursor(map[string][]inheritedRunKey{"src-1": {runKey(1, agent.SubAgentOutputComplete)}})

	blocks, delivered := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
	want := inheritedBlockEnvelope(source, inheritedDeltaStub)
	if blocks[0] != want {
		t.Fatalf("unchanged source block =\n%s\nwant:\n%s", blocks[0], want)
	}
	if strings.Contains(blocks[0], "first source answer") {
		t.Fatalf("stub repeated the earlier output:\n%s", blocks[0])
	}
	if len(delivered) != 0 {
		t.Fatalf("stub delivered cursor entries %+v, want none", delivered)
	}

	legacy := sourceRecordWithRuns("src-2")
	legacyCursor := heldCursor(map[string][]inheritedRunKey{"src-2": {runKey(inheritedLegacySeq, string(StatusComplete))}})
	blocks, delivered = renderInheritedDeliveryBlocks([]agent.SubAgentOutput{legacy}, legacyCursor)
	if blocks[0] != inheritedBlockEnvelope(legacy, inheritedDeltaStub) {
		t.Fatalf("unchanged legacy source block =\n%s\nwant the stub", blocks[0])
	}
	if len(delivered) != 0 {
		t.Fatalf("legacy stub delivered cursor entries %+v, want none", delivered)
	}
}

func TestRenderInheritedDeliveryForkSequences(t *testing.T) {
	t.Run("alternating statuses keep every pair", func(t *testing.T) {
		// One realistic fork: run 1 was delivered complete, run 2 then ended
		// lost, and run 4 completed, so a pair set must hold all three.
		source := sourceRecordWithRuns("src-1",
			deliveredRun(1, "", "answer one"),
			agent.SubAgentRun{Seq: 2, Message: "second branch request", Status: agent.SubAgentOutputLost},
			deliveredRun(4, "later request", "answer four"),
		)
		deliveredKeys := []inheritedRunKey{
			runKey(1, agent.SubAgentOutputComplete),
			runKey(2, agent.SubAgentOutputLost),
			runKey(4, agent.SubAgentOutputComplete),
		}
		first, added := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, nil)
		if !strings.Contains(first[0], "run 2 (lost)") {
			t.Fatalf("first reference is missing the lost run:\n%s", first[0])
		}
		cursor := heldCursor(map[string][]inheritedRunKey{
			"src-1": {runKey(1, agent.SubAgentOutputComplete), runKey(3, agent.SubAgentOutputComplete)},
		})
		cursor = cursor.union(added)
		for _, key := range deliveredKeys {
			if _, ok := cursor["src-1"].runs[key]; !ok {
				t.Fatalf("cursor lost delivered pair %+v: %+v", key, cursor["src-1"].runs)
			}
		}
		if _, ok := cursor["src-1"].runs[runKey(3, agent.SubAgentOutputComplete)]; !ok {
			t.Fatal("cursor lost the pair held from the other fork")
		}
		stub, again := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
		if stub[0] != inheritedBlockEnvelope(source, inheritedDeltaStub) {
			t.Fatalf("delivered source is not a stub:\n%s", stub[0])
		}
		if len(again) != 0 {
			t.Fatalf("stub delivered cursor entries %+v, want none", again)
		}
	})

	t.Run("missing run already held is not reported", func(t *testing.T) {
		source := sourceRecordWithRuns("src-1",
			deliveredRun(1, "", "answer one"),
			deliveredRun(2, "second branch request", "answer two"),
			deliveredRun(4, "later request", "answer four"),
		)
		cursor := heldCursor(map[string][]inheritedRunKey{"src-1": {
			runKey(1, agent.SubAgentOutputComplete),
			runKey(3, agent.SubAgentOutputComplete),
		}})
		blocks, _ := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
		block := blocks[0]
		if !strings.Contains(block, "run 2 (") || !strings.Contains(block, "run 4 (") {
			t.Fatalf("fork delta is missing the unseen runs on this record:\n%s", block)
		}
		if strings.Contains(block, "history skips") {
			t.Fatalf("fork delta reports a gap for a run the recipient already holds:\n%s", block)
		}
	})

	t.Run("missing run not held is reported", func(t *testing.T) {
		source := sourceRecordWithRuns("src-1",
			deliveredRun(1, "", "answer one"),
			deliveredRun(2, "second branch request", "answer two"),
			deliveredRun(4, "later request", "answer four"),
		)
		cursor := heldCursor(map[string][]inheritedRunKey{"src-1": {runKey(1, agent.SubAgentOutputComplete)}})
		blocks, _ := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
		block := blocks[0]
		if !strings.Contains(block, "warning: history skips run 3 (started on another branch of a shared session)") {
			t.Fatalf("fork delta is missing the gap warning:\n%s", block)
		}
		if strings.Contains(block, "runs 2-3") {
			t.Fatalf("gap warning included an already delivered run:\n%s", block)
		}
	})
}

func TestRenderInheritedDeliveryStatusChange(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "answer one"), deliveredRun(2, "request two", "answer two"))
	cursor := heldCursor(map[string][]inheritedRunKey{"src-1": {
		runKey(1, agent.SubAgentOutputComplete),
		runKey(2, agent.SubAgentOutputPending),
	}})
	blocks, delivered := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
	block := blocks[0]
	if !strings.Contains(block, "run 2 (complete)") {
		t.Fatalf("changed status was not rendered:\n%s", block)
	}
	if strings.Contains(block, "run 1 (") {
		t.Fatalf("unchanged run was rendered again:\n%s", block)
	}
	if _, ok := delivered["src-1"].runs[runKey(2, agent.SubAgentOutputComplete)]; !ok {
		t.Fatalf("delivered pairs = %v, want run 2 complete", delivered["src-1"].runs)
	}
}

func TestRenderInheritedDeliveryCancelledIncrease(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	source.CancelledBeforeStart = 3
	cursor := inheritedCursor{"src-1": {
		runs:      map[inheritedRunKey]struct{}{runKey(1, agent.SubAgentOutputComplete): {}},
		cancelled: 1,
	}}

	blocks, delivered := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
	block := blocks[0]
	if block == inheritedBlockEnvelope(source, inheritedDeltaStub) {
		t.Fatal("a cancelled-before-start increase rendered the no-news stub")
	}
	if !strings.Contains(block, "warning: 2 more accepted requests were cancelled before they started") {
		t.Fatalf("cancelled increase is not reported for the increase only:\n%s", block)
	}
	if strings.Contains(block, "run 1 (") {
		t.Fatalf("cancelled increase repeated an already delivered run:\n%s", block)
	}
	if delivered["src-1"].cancelled != 3 {
		t.Fatalf("delivered cancelled count = %d, want the observed 3", delivered["src-1"].cancelled)
	}

	seenAll := inheritedCursor{"src-1": {
		runs:      map[inheritedRunKey]struct{}{runKey(1, agent.SubAgentOutputComplete): {}},
		cancelled: 3,
	}}
	blocks, delivered = renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, seenAll)
	if blocks[0] != inheritedBlockEnvelope(source, inheritedDeltaStub) {
		t.Fatalf("a reported cancelled increase was reported again:\n%s", blocks[0])
	}
	if len(delivered) != 0 {
		t.Fatalf("repeated stub delivered cursor entries %+v, want none", delivered)
	}
}

func TestRenderInheritedDeliveryLatestRunLooksBackAtFullHistory(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"), deliveredRun(2, "request two", ""))
	cursor := heldCursor(map[string][]inheritedRunKey{"src-1": {runKey(1, agent.SubAgentOutputComplete)}})
	blocks, _ := renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
	block := blocks[0]
	if !strings.Contains(block, "warning: the latest run (run 2) completed with no output") {
		t.Fatalf("delta lost the earlier-complete-output lookback:\n%s", block)
	}
}

func TestRenderInheritedDeliveryDoesNotMutateRecords(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"), agent.SubAgentRun{
		Seq: 2, Message: "request two", ContextFrom: []string{"dest-9"}, Status: agent.SubAgentOutputComplete, Output: "answer two",
	})
	before := source.Clone()
	cursor := heldCursor(map[string][]inheritedRunKey{"src-1": {runKey(1, agent.SubAgentOutputComplete)}})
	_, _ = renderInheritedDeliveryBlocks([]agent.SubAgentOutput{source}, cursor)
	if !reflect.DeepEqual(source, before) {
		t.Fatalf("render mutated the source record:\n%+v\nwant:\n%+v", source, before)
	}
}

func TestPrepareInheritedContextDeltaCap(t *testing.T) {
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	large := deliveredRun(1, "", strings.Repeat("word ", 2000))
	source := sourceRecordWithRuns("src-1", large, deliveredRun(2, "request two", "second source answer"))
	putOutputRecord(t, s, scope, source)
	deps := SubAgentHandlerDeps{Supervisor: s, GroupScope: scope}
	ctx := context.Background()

	fullSection := inheritedSection(renderInheritedBlocks([]agent.SubAgentOutput{source}))
	fullTokens, err := provider.EstimateMessageTokens(ctx, "gpt-4o", provider.Message{Role: provider.MessageRoleUser, Content: fullSection})
	if err != nil {
		t.Fatalf("estimate full section: %v", err)
	}
	full, _, _, err := prepareInheritedContext(ctx, deps, inheritedTestParams("src-1"))
	if err != nil {
		t.Fatalf("uncapped full render: %v", err)
	}
	if full != fullSection {
		t.Fatal("a first reference did not render the full section")
	}

	deltaParams := inheritedTestParams("src-1")
	deltaParams.cursor = heldCursor(map[string][]inheritedRunKey{"src-1": {runKey(1, agent.SubAgentOutputComplete)}})
	deltaParams.model = inheritedTestModel((fullTokens - 10) * 4)
	delta, _, delivered, err := prepareInheritedContext(ctx, deps, deltaParams)
	if err != nil {
		t.Fatalf("delta over the full-history size was rejected: %v", err)
	}
	if !strings.Contains(delta, "second source answer") || strings.Contains(delta, "run 1 (") {
		t.Fatalf("delta section is not the new material only:\n%s", delta)
	}
	if _, ok := delivered["src-1"].runs[runKey(2, agent.SubAgentOutputComplete)]; !ok {
		t.Fatalf("delta delivered cursor entries = %+v, want run 2", delivered)
	}

	fullParams := inheritedTestParams("src-1")
	fullParams.model = inheritedTestModel((fullTokens - 10) * 4)
	if _, _, _, err := prepareInheritedContext(ctx, deps, fullParams); err == nil {
		t.Fatal("the same full history was accepted under a cap it exceeds")
	}
}

// newInheritedDeliveryFixture builds a resumable recipient session plus a
// scope-owned source record, so the follow-up handler can be driven end to end.
func newInheritedDeliveryFixture(t *testing.T, source agent.SubAgentOutput, runner AgentRunner) (SubAgentHandlerDeps, *Supervisor, string) {
	t.Helper()
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec: Spec{AgentID: "dest-1", AgentType: AgentTypeReview, Task: "inspect code"},
		Request: agent.RunRequest{
			Prompt: promptWithConversation("initial task"),
			Limits: agent.Limits{MaxTurns: 2, MaxTokens: 9},
		},
		Conversation: []agent.Message{
			{Role: agent.MessageRoleUser, Content: "initial task"},
			{Role: agent.MessageRoleAssistant, Content: "first answer"},
		},
		TurnCount: 1,
	})
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	source.Origin = s.origin
	putOutputRecord(t, s, scope, source)
	// A follow-up target must belong to the live scope, which is judged by its
	// own output record.
	putOutputRecord(t, s, scope, agent.SubAgentOutput{
		AgentID: "dest-1", AgentType: string(AgentTypeReview), Status: string(StatusComplete), BatchID: testBatchID(1), Output: "first answer", Origin: s.origin,
	})
	deps := SubAgentHandlerDeps{
		SubAgentCfg:  config.SubAgentConfig{MaxTurns: 5, MaxTokens: 100, MaxFollowUps: 10},
		Events:       noopEventSink{},
		SessionStore: store,
		Supervisor:   s,
		GroupScope:   scope,
		Runner:       runner,
	}
	return deps, s, scope
}

// echoingRunner commits the request's own conversation plus one assistant
// reply, the shape a real run leaves behind, and records the last request.
func echoingRunner(capture *agent.RunRequest) *mockRunner {
	return &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		if capture != nil {
			*capture = req
		}
		conversation := slices.Clone(req.SourceConversation)
		for _, message := range req.Prompt.Conversation {
			conversation = append(conversation, agent.Message{
				Role:    agent.MessageRole(message.Role),
				Content: message.Content,
				Images:  agent.ImageBlocksFromProvider(message.Images),
			})
		}
		conversation = append(conversation, agent.Message{Role: agent.MessageRoleAssistant, Content: "done"})
		return agent.RunState{Conversation: conversation, TurnCount: 1, TokenCount: 100, StopReason: agent.StopReasonComplete}, nil
	}}
}

// freezingRunner commits the request conversation in the form the agent save
// path leaves an image turn: the dispatch user message keeps the image
// placeholder frozen into its text and records the user's own words. It mirrors
// agent.freezeImagePlaceholders for the final user message.
func freezingRunner(token string, capture *agent.RunRequest) *mockRunner {
	return &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		if capture != nil {
			*capture = req
		}
		conversation := slices.Clone(req.SourceConversation)
		for _, message := range req.Prompt.Conversation {
			conversation = append(conversation, agent.Message{
				Role:    agent.MessageRole(message.Role),
				Content: message.Content,
				Images:  agent.ImageBlocksFromProvider(message.Images),
			})
		}
		if last := len(conversation) - 1; last >= 0 && conversation[last].Role == agent.MessageRoleUser {
			if conversation[last].RequestText == "" {
				conversation[last].RequestText = agent.UserRequestText(conversation[last])
			}
			conversation[last].Content += "\n" + token
			conversation[last].ProviderMetadata = &agent.MessageProviderMetadata{ImagePlaceholders: []string{token}}
			conversation[last].VisionRouted = true
		}
		conversation = append(conversation, agent.Message{Role: agent.MessageRoleAssistant, Content: "done"})
		return agent.RunState{Conversation: conversation, TurnCount: 1, TokenCount: 100, StopReason: agent.StopReasonComplete}, nil
	}}
}

// newVisionDeliveryFixture is the follow-up fixture with a vision recipient, so
// follow-ups reattach the image payload and the save path freezes placeholders.
func newVisionDeliveryFixture(t *testing.T, source agent.SubAgentOutput, runner AgentRunner) (SubAgentHandlerDeps, *Supervisor, string) {
	t.Helper()
	deps, s, scope := newInheritedDeliveryFixture(t, source, runner)
	deps.GroupScope = scope
	deps.SessionStore.mu.Lock()
	session := deps.SessionStore.sessions["dest-1"]
	session.Spec.AgentType = AgentTypeVision
	session.Spec.Images = []provider.ImageBlock{{Data: "AAAA", MediaType: "image/png"}}
	deps.SessionStore.mu.Unlock()
	return deps, s, scope
}

func TestFollowUpContextFromVisionImageDeliveryAdvances(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	const token = "[image: 10x20 png]"
	var captured agent.RunRequest
	deps, s, scope := newVisionDeliveryFixture(t, source, freezingRunner(token, &captured))

	first := followUpDeliveryContext(t, deps)
	if !strings.Contains(first, "first source answer") {
		t.Fatalf("first vision follow-up did not send the full source history:\n%s", first)
	}
	if dispatch := captured.SourceConversation[len(captured.SourceConversation)-1]; len(dispatch.Images) == 0 {
		t.Fatal("vision follow-up dispatch carried no image payload")
	}
	if _, cursor, ok := deps.SessionStore.snapshotConversation("dest-1"); !ok || len(cursor) == 0 {
		t.Fatalf("frozen image dispatch did not advance the cursor: %+v", cursor)
	}

	source.Runs = append(source.Runs, deliveredRun(2, "dig deeper", "second source answer"))
	source.Output = "second source answer"
	putOutputRecord(t, s, scope, source)

	second := followUpDeliveryContext(t, deps)
	if !strings.Contains(second, "second source answer") || strings.Contains(second, "first source answer") {
		t.Fatalf("frozen image delta repeated old material:\n%s", second)
	}

	third := followUpDeliveryContext(t, deps)
	want := "continue\n\n" + inheritedSection([]string{inheritedBlockEnvelope(source, inheritedDeltaStub)}) + "\n" + token
	if third != want {
		t.Fatalf("repeated vision reference =\n%q\nwant only the no-news stub", third)
	}
}

// followUpDeliveryContext runs one follow_up for the fixture recipient
// referencing src-1 and returns the delivered user message from the stored
// conversation.
func followUpDeliveryContext(t *testing.T, deps SubAgentHandlerDeps) string {
	t.Helper()
	if _, err := NewFollowUpHandler(deps)(batchCtx(testBatchID(9)), map[string]any{
		"agent_id":     "dest-1",
		"message":      "continue",
		"context_from": []any{"src-1"},
	}); err != nil {
		t.Fatalf("follow_up handler error: %v", err)
	}
	conversation, _, ok := deps.SessionStore.snapshotConversation("dest-1")
	if !ok {
		t.Fatal("recipient session disappeared after the follow-up")
	}
	for i := len(conversation) - 1; i >= 0; i-- {
		if conversation[i].Role == agent.MessageRoleUser {
			return conversation[i].Content
		}
	}
	t.Fatal("stored conversation has no user message")
	return ""
}

func TestFollowUpContextFromRendersDeltaThenStub(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	deps, s, scope := newInheritedDeliveryFixture(t, source, echoingRunner(nil))

	first := followUpDeliveryContext(t, deps)
	if !strings.Contains(first, "first source answer") {
		t.Fatalf("first reference did not send the full source history:\n%s", first)
	}

	second := followUpDeliveryContext(t, deps)
	if second != "continue\n\n"+inheritedSection([]string{inheritedBlockEnvelope(source, inheritedDeltaStub)}) {
		t.Fatalf("repeat reference =\n%q\nwant only the no-news stub", second)
	}
	if strings.Contains(second, "first source answer") {
		t.Fatalf("repeat reference repeated delivered output:\n%s", second)
	}

	source.Runs = append(source.Runs, deliveredRun(2, "dig deeper", "second source answer"))
	source.Output = "second source answer"
	putOutputRecord(t, s, scope, source)

	third := followUpDeliveryContext(t, deps)
	if !strings.Contains(third, "run 2 (complete)") || !strings.Contains(third, "second source answer") {
		t.Fatalf("new source run was not delivered:\n%s", third)
	}
	if strings.Contains(third, "first source answer") || strings.Contains(third, "run 1 (") {
		t.Fatalf("delta repeated the already delivered run:\n%s", third)
	}
}

// TestFollowUpContextFromQuotedSectionDoesNotCountRetention proves retention is
// judged on the dispatch message, not on any text that happens to quote the
// rendered section, and that later compaction of the quoted old turn does not
// reset delivery.
func TestFollowUpContextFromQuotedSectionDoesNotCountRetention(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	deps, _, _ := newInheritedDeliveryFixture(t, source, echoingRunner(nil))
	section := inheritedSection([]string{renderInheritedBlock(source)})
	quote := agent.Message{Role: agent.MessageRoleUser, Content: "earlier notes:\n\n" + section}
	store := deps.SessionStore
	store.mu.Lock()
	session := store.sessions["dest-1"]
	session.Conversation = append(slices.Clone(session.Conversation), quote)
	store.mu.Unlock()

	first := followUpDeliveryContext(t, deps)
	if !strings.Contains(first, "first source answer") {
		t.Fatalf("first reference did not send the full source history:\n%s", first)
	}
	second := followUpDeliveryContext(t, deps)
	if second != "continue\n\n"+inheritedSection([]string{inheritedBlockEnvelope(source, inheritedDeltaStub)}) {
		t.Fatalf("a quoting message counted as retention:\n%s", second)
	}
}

func TestFollowUpContextFromReRendersUntilRetained(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	var captured agent.RunRequest
	dropping := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		captured = req
		return agent.RunState{
			Conversation: []agent.Message{
				{Role: agent.MessageRoleUser, Content: "initial task"},
				{Role: agent.MessageRoleAssistant, Content: "first answer"},
				{Role: agent.MessageRoleAssistant, Content: "done"},
			},
			TurnCount: 1, StopReason: agent.StopReasonComplete,
		}, nil
	}}
	deps, _, _ := newInheritedDeliveryFixture(t, source, dropping)

	_ = followUpDeliveryContext(t, deps)
	if last := captured.SourceConversation[len(captured.SourceConversation)-1].Content; !strings.Contains(last, "first source answer") {
		t.Fatalf("first reference did not send the full source history:\n%s", last)
	}
	if _, cursor, ok := deps.SessionStore.snapshotConversation("dest-1"); !ok || len(cursor) != 0 {
		t.Fatalf("cursor advanced for a prompt the run did not retain: %+v", cursor)
	}

	deps.Runner = echoingRunner(nil)
	retry := followUpDeliveryContext(t, deps)
	if !strings.Contains(retry, "first source answer") {
		t.Fatalf("retry did not re-render the full history:\n%s", retry)
	}
	repeated := followUpDeliveryContext(t, deps)
	if repeated != "continue\n\n"+inheritedSection([]string{inheritedBlockEnvelope(source, inheritedDeltaStub)}) {
		t.Fatalf("retained retry did not advance the cursor:\n%s", repeated)
	}
}

func TestFollowUpContextFromRejectedDispatchDoesNotAdvance(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	deps, s, scope := newInheritedDeliveryFixture(t, source, echoingRunner(nil))

	if first := followUpDeliveryContext(t, deps); !strings.Contains(first, "first source answer") {
		t.Fatalf("first reference did not send the full source history:\n%s", first)
	}

	source.Runs = append(source.Runs, deliveredRun(2, "dig deeper", "second source answer"))
	putOutputRecord(t, s, scope, source)

	// An unacknowledged job for the recipient makes admission reject the call
	// before the child starts, so this delivery must not count.
	putJobState(t, s, "dest-1", scope, false)
	if _, err := NewFollowUpHandler(deps)(batchCtx(testBatchID(9)), map[string]any{
		"agent_id":     "dest-1",
		"message":      "continue",
		"context_from": []any{"src-1"},
	}); err == nil {
		t.Fatal("follow_up was admitted while the recipient already had an outstanding job")
	}
	s.mu.Lock()
	delete(s.jobs, "dest-1")
	s.mu.Unlock()

	next := followUpDeliveryContext(t, deps)
	if !strings.Contains(next, "second source answer") {
		t.Fatalf("a rejected dispatch advanced the cursor:\n%s", next)
	}
}

// TestFollowUpContextFromRunErrorDoesNotAdvance pins the failed provider path:
// the run retains no prompt, so the cursor stays at its base and the next
// reference renders the full history.
func TestFollowUpContextFromRunErrorDoesNotAdvance(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	deps, _, _ := newInheritedDeliveryFixture(t, source, &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		return agent.RunState{}, errors.New("provider failed")
	}})

	// A provider failure may be reported as a failed result rather than an
	// error; either way its retained conversation has no dispatch message.
	_, _ = NewFollowUpHandler(deps)(batchCtx(testBatchID(9)), map[string]any{
		"agent_id":     "dest-1",
		"message":      "continue",
		"context_from": []any{"src-1"},
	})
	if _, cursor, ok := deps.SessionStore.snapshotConversation("dest-1"); !ok || len(cursor) != 0 {
		t.Fatalf("cursor advanced for a failed run: %+v", cursor)
	}
	// A failed run that retains no conversation also leaves the session
	// unresumable (validateFollowUp rejects an empty conversation), so the
	// cursor is all that remains to assert here.
}

// TestFollowUpContextFromLaterCompactionKeepsCursor pins the approved rule: the
// delivering run must save its own message, and a later compaction of older
// turns does not reset delivery.
func TestFollowUpContextFromLaterCompactionKeepsCursor(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	deps, s, scope := newInheritedDeliveryFixture(t, source, echoingRunner(nil))
	if first := followUpDeliveryContext(t, deps); !strings.Contains(first, "first source answer") {
		t.Fatalf("first reference did not send the full source history:\n%s", first)
	}

	// A later compaction rewrites the stored conversation into a summary plus
	// new turns, without the section, exactly as normal summarisation does.
	compacted := []agent.Message{
		{Role: agent.MessageRoleSummary, Content: "summary of earlier work"},
		{Role: agent.MessageRoleUser, Content: "later request"},
		{Role: agent.MessageRoleAssistant, Content: "later answer"},
	}
	deps.SessionStore.mu.Lock()
	stored := deps.SessionStore.sessions["dest-1"]
	stored.Conversation = compacted
	deps.SessionStore.mu.Unlock()

	source.Runs = append(source.Runs, deliveredRun(2, "dig deeper", "second source answer"))
	source.Output = "second source answer"
	putOutputRecord(t, s, scope, source)

	next := followUpDeliveryContext(t, deps)
	if !strings.Contains(next, "second source answer") || strings.Contains(next, "first source answer") {
		t.Fatalf("a later compaction reset the cursor:\n%s", next)
	}
}

// TestSessionStoreUpdateReplacesCursorWithConversation pins that a stale base
// Update replaces conversation and cursor together.
func TestSessionStoreUpdateReplacesCursorWithConversation(t *testing.T) {
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:         Spec{AgentID: "dest-1"},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "base"}},
	})
	stale, staleCursor, ok := store.snapshotConversation("dest-1")
	if !ok {
		t.Fatal("session missing")
	}
	newer := inheritedCursor{"src-1": {runs: map[inheritedRunKey]struct{}{runKey(2, agent.SubAgentOutputComplete): {}}}}
	if !store.Update("dest-1", SessionUpdateParams{
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "newer"}},
		inherited:    newer,
	}) {
		t.Fatal("Update refused a live session")
	}
	if !store.Update("dest-1", SessionUpdateParams{Conversation: stale, inherited: staleCursor}) {
		t.Fatal("Update refused a live session")
	}
	conversation, cursor, ok := store.snapshotConversation("dest-1")
	if !ok || len(conversation) != 1 || conversation[0].Content != "base" {
		t.Fatalf("stale Update conversation = %+v, want its own base", conversation)
	}
	if len(cursor) != 0 {
		t.Fatalf("stale Update cursor = %+v, want its own empty base", cursor)
	}
}

func TestSpecializedDelegationCursorScopedToRecipient(t *testing.T) {
	source := sourceRecordWithRuns("src-1", deliveredRun(1, "", "first source answer"))
	deps := minimalDeps(echoingRunner(nil))
	deps.SubAgentCfg.MaxFollowUps = 10
	deps.SessionStore = NewSessionStore()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	scope := newOutputScope(s)
	deps.Supervisor = s
	deps.GroupScope = scope
	source.Origin = s.origin
	putOutputRecord(t, s, scope, source)

	delegate := func() string {
		var captured agent.RunRequest
		deps.Runner = echoingRunner(&captured)
		input := contextFromTestInput()
		input["context_from"] = []any{"src-1"}
		res, err := newSpecializedHandler(AgentTypeExplore, deps)(batchCtx(testBatchID(9)), input)
		if err != nil {
			t.Fatalf("specialized handler error: %v", err)
		}
		execution, ok := res.(tool.ExecutionResult)
		if !ok {
			t.Fatalf("result type = %T, want tool.ExecutionResult", res)
		}
		if _, ok := execution.Value.(Result); !ok {
			t.Fatalf("result value = %#v, want delegation.Result", execution.Value)
		}
		return captured.Prompt.Conversation[len(captured.Prompt.Conversation)-1].Content
	}

	if firstRecipientTask := delegate(); !strings.Contains(firstRecipientTask, "first source answer") {
		t.Fatalf("initial delegation did not receive the full source history:\n%s", firstRecipientTask)
	}

	source.Runs = append(source.Runs, deliveredRun(2, "dig deeper", "second source answer"))
	source.Output = "second source answer"
	putOutputRecord(t, s, scope, source)

	if secondRecipientTask := delegate(); !strings.Contains(secondRecipientTask, "first source answer") || !strings.Contains(secondRecipientTask, "second source answer") {
		t.Fatalf("a different recipient did not receive the full source history:\n%s", secondRecipientTask)
	}

	// The first recipient's initial delivery is honoured by its first follow-up.
	deps.Runner = echoingRunner(nil)
	var sessions []string
	deps.SessionStore.mu.Lock()
	for id := range deps.SessionStore.sessions {
		sessions = append(sessions, id)
	}
	deps.SessionStore.mu.Unlock()
	if len(sessions) != 2 {
		t.Fatalf("stored sessions = %v, want the two recipients", sessions)
	}
	slices.Sort(sessions)
	followUpTarget := sessions[0]
	if _, err := NewFollowUpHandler(deps.SubAgentHandlerDeps)(batchCtx(testBatchID(9)), map[string]any{
		"agent_id":     followUpTarget,
		"message":      "continue",
		"context_from": []any{"src-1"},
	}); err != nil {
		t.Fatalf("follow_up handler error: %v", err)
	}
	conversation, _, ok := deps.SessionStore.snapshotConversation(followUpTarget)
	if !ok {
		t.Fatal("recipient session disappeared after the follow-up")
	}
	var last string
	for i := len(conversation) - 1; i >= 0; i-- {
		if conversation[i].Role == agent.MessageRoleUser {
			last = conversation[i].Content
			break
		}
	}
	if strings.Contains(last, "first source answer") || !strings.Contains(last, "second source answer") {
		t.Fatalf("follow-up to the first recipient was not a delta:\n%s", last)
	}
}

func TestSaveChildSessionStoresInheritedCursor(t *testing.T) {
	cursor := inheritedCursor{"src-1": {runs: map[inheritedRunKey]struct{}{runKey(1, agent.SubAgentOutputComplete): {}}}}
	tests := []struct {
		name         string
		req          agent.RunRequest
		conversation []agent.Message
		wantStored   bool
	}{
		{
			name: "retained",
			req: agent.RunRequest{Prompt: prompt.AssemblyOptions{Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "task\n\nSECTION"},
			}}},
			conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "task\n\nSECTION"}, {Role: agent.MessageRoleAssistant, Content: "done"}},
			wantStored:   true,
		},
		{
			name: "not retained",
			req: agent.RunRequest{Prompt: prompt.AssemblyOptions{Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "task\n\nSECTION"},
			}}},
			conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "task"}, {Role: agent.MessageRoleAssistant, Content: "done"}},
		},
		{
			// The first vision dispatch is recorded even though the save path froze
			// the image placeholder into the text and recorded the user's words.
			name: "retained with a frozen image placeholder",
			req: agent.RunRequest{Prompt: prompt.AssemblyOptions{Conversation: []provider.Message{
				{Role: provider.MessageRoleUser, Content: "task\n\nSECTION", Images: []provider.ImageBlock{{Data: "AAAA", MediaType: "image/png"}}},
			}}},
			conversation: []agent.Message{{
				Role:             agent.MessageRoleUser,
				Content:          "task\n\nSECTION\n[image: ? png]",
				RequestText:      "task\n\nSECTION",
				VisionRouted:     true,
				ProviderMetadata: &agent.MessageProviderMetadata{ImagePlaceholders: []string{"[image: ? png]"}},
			}, {Role: agent.MessageRoleAssistant, Content: "done"}},
			wantStored: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := NewSessionStore()
			spec := Spec{
				AgentID:          "dest-1",
				AgentType:        AgentTypeVision,
				InheritedContext: "SECTION",
				inherited:        inheritedDispatch{delivered: cursor},
			}
			if !saveChildSession(store, spec, tc.req, agent.RunState{Conversation: tc.conversation}, TokenUsage{}, nil) {
				t.Fatal("saveChildSession reported a refused save")
			}
			session, ok := store.Get("dest-1")
			if !ok {
				t.Fatal("saved session is missing")
			}
			if got := len(session.inheritedSeen); (got > 0) != tc.wantStored {
				t.Fatalf("stored cursor entries = %d, want stored = %t", got, tc.wantStored)
			}
			if tc.wantStored {
				if _, ok := session.inheritedSeen["src-1"].runs[runKey(1, agent.SubAgentOutputComplete)]; !ok {
					t.Fatalf("stored cursor = %+v, want the delivered run", session.inheritedSeen)
				}
			}
			if len(session.Spec.inherited.base) != 0 || len(session.Spec.inherited.delivered) != 0 {
				t.Fatalf("stored spec retained transient cursor maps: %+v", session.Spec.inherited)
			}
		})
	}
}
