package agent

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

// TestSegmentedRetrySteeredNoFitKeepsStateAndReportsFailure calibrates the
// budget at runtime: the first stage plan fits the chosen window, and only the
// retry steering appended to its final message pushes the request over, so the
// ladder fails with retry_does_not_fit without a second provider call or any
// committed state.
func TestSegmentedRetrySteeredNoFitKeepsStateAndReportsFailure(t *testing.T) {
	full := segmentStageConversation()
	// Generous segment limits and a 100% compaction threshold keep the segment
	// decision append at the narrow calibrated window, so the probe and the
	// failing run build the same plan.
	policy := segmentedCompactionPolicy()
	policy.MaxChainPercent = 100
	policy.MaxPostCompactionPercent = 100
	probe := &fakeProvider{responses: []provider.ChatResponse{retryEmptyReply(), summaryResponse("appended facts")}}
	probeReq := segmentedCompactionRequest(probe, policy)
	probeReq.ModelBudget.CompactionThreshold = 1
	probeState := stateFromMessages(full)
	candidate, ok := selectCompactionCandidate(probeState.Lineage, nil)
	if !ok {
		t.Fatal("selectCompactionCandidate() ok = false, want true")
	}
	if _, err := (summarizeCompactor{}).Compact(context.Background(), probeReq, probeState, 1, candidate, ""); err != nil {
		t.Fatalf("probe Compact() error = %v", err)
	}
	if len(probe.requests) != 2 {
		t.Fatalf("probe summary calls = %d, want 2", len(probe.requests))
	}
	budget := probeReq.ModelBudget
	budget.ContextSize = 100000
	firstEstimate, err := provider.EstimateChatRequestTokens(context.Background(), probe.requests[0])
	if err != nil {
		t.Fatalf("estimate first request: %v", err)
	}
	retryEstimate, err := provider.EstimateChatRequestTokens(context.Background(), probe.requests[1])
	if err != nil {
		t.Fatalf("estimate retry request: %v", err)
	}
	fits := func(request provider.ChatRequest) bool {
		t.Helper()
		fit, err := budget.FitCompactionRequest(context.Background(), request)
		if err != nil {
			t.Fatalf("FitCompactionRequest() error = %v", err)
		}
		return fit.Fits
	}
	maxContextSize := max(firstEstimate, retryEstimate) + 512
	// Fit is monotonic in ContextSize, so binary search finds the first fitting size.
	smallestFit := func(request provider.ChatRequest) int {
		i := sort.Search(maxContextSize, func(i int) bool {
			budget.ContextSize = i + 1
			return fits(request)
		})
		if i == maxContextSize {
			return 0
		}
		return i + 1
	}
	firstFitsAt := smallestFit(probe.requests[0])
	retryFitsAt := smallestFit(probe.requests[1])
	budget.ContextSize = maxContextSize
	if firstFitsAt == 0 || retryFitsAt <= firstFitsAt {
		t.Fatalf("fit thresholds first=%d retry=%d, want the first plan to fit before its steered retry", firstFitsAt, retryFitsAt)
	}
	providerStub := &fakeProvider{responses: []provider.ChatResponse{retryEmptyReply()}}
	req := segmentedCompactionRequest(providerStub, policy)
	req.ModelBudget.CompactionThreshold = 1
	req.ModelBudget.ContextSize = retryFitsAt - 1
	state := stateFromMessages(full)
	before := state.Clone()
	archive := &fakeHistoryArchive{note: "[steiner:history] archived"}
	req.HistoryArchive = archive
	req.CompactionLogPath = filepath.Join(t.TempDir(), "compaction.log")
	var rec eventRecorder
	req.Events = rec.sink()
	_, applied, _, err := (&Runner{}).compactConversationForBudgetWithSteering(context.Background(), req, &state, 1, nil, map[string]bool{}, new(int), "")
	var summaryErr *compactionSummaryError
	if !errors.As(err, &summaryErr) || summaryErr.Reason != summaryFailRetryNoFit || summaryErr.Attempts != 1 || len(summaryErr.Details) != 1 {
		t.Fatalf("compaction error = %v, want retry_does_not_fit with first attempt details (first fits at %d, retry fits at %d, window %d)", err, firstFitsAt, retryFitsAt, req.ModelBudget.ContextSize)
	}
	if applied || len(providerStub.requests) != 1 {
		t.Fatalf("applied = %t, provider calls = %d, want no adoption and one request", applied, len(providerStub.requests))
	}
	if !reflect.DeepEqual(state, before) {
		t.Fatal("failed retry changed conversation or lineage")
	}
	if len(archive.notes) != 0 || len(archive.appends) != 0 {
		t.Fatalf("archive Note calls = %d, Append calls = %d, want none", len(archive.notes), len(archive.appends))
	}
	if lines := segmentDecisionLines(t, req.CompactionLogPath); len(lines) != 0 {
		t.Fatalf("segment decision log = %v, want none for failed retry", lines)
	}
	var failed bool
	for _, event := range rec.snapshot() {
		if event.Type != output.EventTypeContextDiagnostics {
			continue
		}
		payload, ok := output.AsContextCompactionEvent(event.Payload)
		if ok && payload.CompactionResult == output.CompactionResultFailed {
			failed = payload.SummaryFailureReason == summaryFailRetryNoFit && payload.SummaryAttempts == 1
		}
	}
	if !failed {
		t.Fatal("failed compaction diagnostics omitted retry_does_not_fit")
	}
}

// TestSegmentedAppendRetryAfterRetirementDropsBackendState proves a chained
// append retry after the first call retired the backend state keeps the append
// source, drops BackendState from the retry request, and commits the retired
// marker cleared while still appending sequence N+1.
func TestSegmentedAppendRetryAfterRetirementDropsBackendState(t *testing.T) {
	full := segmentStageConversation()
	state := stateFromMessages(full)
	state.Lineage.Generations[0].BackendState = []byte(`{"transcript":"main"}`)
	retired := retryEmptyReply()
	retired.ClearBackendState = true
	providerStub := &fakeProvider{responses: []provider.ChatResponse{
		retired,
		summaryResponse("appended after retirement"),
	}}
	req := segmentedCompactionRequest(providerStub, segmentedCompactionPolicy())
	req.CompactionLogPath = filepath.Join(t.TempDir(), "compaction.log")
	applied, compacted, _, err := (&Runner{}).compactConversationForBudgetWithSteering(context.Background(), req, &state, 1, nil, map[string]bool{}, new(int), "")
	if err != nil || !applied || !compacted {
		t.Fatalf("compaction applied=%t compacted=%t error=%v, want appended retry", applied, compacted, err)
	}
	if len(providerStub.requests) != 2 {
		t.Fatalf("ChatCompletion calls = %d, want 2", len(providerStub.requests))
	}
	first, retry := providerStub.requests[0], providerStub.requests[1]
	if len(first.BackendState) == 0 {
		t.Fatal("first request carries no backend state, want the generation's state")
	}
	if retry.BackendState != nil {
		t.Fatalf("retry backend state = %s, want none after retirement", retry.BackendState)
	}
	if len(first.Messages) != len(retry.Messages) {
		t.Fatalf("retry messages = %d, want %d: the retry must keep the append source", len(retry.Messages), len(first.Messages))
	}
	last := len(first.Messages) - 1
	for i := 0; i < last; i++ {
		if !reflect.DeepEqual(retry.Messages[i], first.Messages[i]) {
			t.Fatalf("retry message %d differs from the first request, want the append source kept", i)
		}
	}
	if first.Messages[last].Content != appendInstructionLiteral {
		t.Fatalf("first instruction = %q, want append instruction %q", first.Messages[last].Content, appendInstructionLiteral)
	}
	if got, want := retry.Messages[last].Content, appendInstructionLiteral+"\n\n"+prompt.RenderCompactionRetryInstruction(prompt.CompactionRetry{}); got != want {
		t.Fatalf("retry instruction = %q, want the append instruction with steering appended %q", got, want)
	}
	latest := state.Lineage.Generations[len(state.Lineage.Generations)-1]
	if len(latest.SummaryPrefix) != 4 {
		t.Fatalf("adopted prefix = %+v, want two prior segments, segment 3 and a tail", latest.SummaryPrefix)
	}
	if got, want := mustJSON(t, latest.SummaryPrefix[:2]), mustJSON(t, full[:2]); !bytes.Equal(got, want) {
		t.Fatalf("earlier segments = %s, want byte-identical %s", got, want)
	}
	if segment := latest.SummaryPrefix[2].Segment; segment == nil || segment.Sequence != 3 || segment.SourceMessageCount != 2 {
		t.Fatalf("appended segment metadata = %+v, want sequence 3 and count 2", latest.SummaryPrefix[2].Segment)
	}
	if latest.BackendState != nil || state.Lineage.Generations[0].BackendState != nil {
		t.Fatalf("committed backend state = %s / %s, want the retired state cleared from both generations", latest.BackendState, state.Lineage.Generations[0].BackendState)
	}
	lines := segmentDecisionLines(t, req.CompactionLogPath)
	wantLine := "segment_decision action=append reason=append sequence=3"
	if len(lines) != 1 || !strings.HasPrefix(lines[0], wantLine) {
		t.Fatalf("segment decisions = %q, want exactly one append decision %q", lines, wantLine)
	}
}

func TestSegmentedPlainEmptySourceDropsBlockOnlyAndRetainsSummary(t *testing.T) {
	state := plainFallbackState()
	candidate, ok := selectCompactionCandidate(state.Lineage, nil)
	if !ok {
		t.Fatal("selectCompactionCandidate() ok = false, want true")
	}
	req := segmentedCompactionRequest(oneSummaryProvider("plain body"), segmentedCompactionPolicy())
	outcome, err := summarizeCompactor{}.Compact(context.Background(), req, state, 1, candidate, "")
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	if outcome.segmentDecision == nil || outcome.segmentDecision.Reason != segmentReasonEmptySource {
		t.Fatalf("plain outcome decision = %+v, want empty-source fallback", outcome.segmentDecision)
	}
	if outcome.RequestBlock != output.RequestBlockCarried {
		t.Fatalf("plain outcome request block = %q, want carried", outcome.RequestBlock)
	}
	// The state below is synthetic on purpose. A summarizer must return text, so
	// it cannot produce a block-only reply, but stripping the history note or
	// other summary content can leave only the request block. Construct that
	// stored shape so the block drop is exercised against it.
	blockOnly := withRequestBlock("", "old request")
	blockState := outcome.State.Clone()
	latest := &blockState.Lineage.Generations[len(blockState.Lineage.Generations)-1]
	if len(latest.SummaryPrefix) != 1 || latest.SummaryPrefix[0].Segment != nil {
		t.Fatalf("plain summary prefix = %+v, want one plain summary", latest.SummaryPrefix)
	}
	latest.SummaryPrefix[0].Content = blockOnly
	blockState.Conversation = blockState.Lineage.FullMessages()
	outcome.State = blockState
	outcome.SummaryText = blockOnly
	if body, _, ok := SplitRequestBlock(blockOnly); !ok || body != "" {
		t.Fatalf("pre-drop summary = %q (body=%q ok=%t), want a block-only summary", blockOnly, body, ok)
	}
	stages := summarizeCompactionStages{fitRunner: func(context.Context, RunRequest, RunState) (prompt.RequestTokenBudget, error) {
		return prompt.RequestTokenBudget{Fits: true}, nil
	}}
	adopted, ok := stages.adoptWithoutRequestBlock(context.Background(), req, outcome, &compactionBudgetMissError{err: errors.New("over budget")})
	if !ok {
		t.Fatal("adoptWithoutRequestBlock() ok = false, want the block-only plain summary adoption")
	}
	prefix := adopted.State.Lineage.Generations[len(adopted.State.Lineage.Generations)-1].SummaryPrefix
	if len(prefix) != 1 || prefix[0].Segment != nil || prefix[0].Content != "" {
		t.Fatalf("plain summary prefix = %+v, want one preserved empty summary", prefix)
	}
	if adopted.SummaryText != "" || adopted.RequestBlock != output.RequestBlockDropped {
		t.Fatalf("adopted summary = %q, block status = %q, want retained empty body and dropped block", adopted.SummaryText, adopted.RequestBlock)
	}
}
