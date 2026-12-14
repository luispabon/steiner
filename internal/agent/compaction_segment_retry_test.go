package agent

import (
	"bytes"
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/provider"
)

// TestSegmentedAppendRetryKeepsPlanAndAppendsSegment proves an empty-summary
// retry resends the first plan with only tail steering, then appends sequence
// N+1 and leaves the earlier segments byte-identical.
func TestSegmentedAppendRetryKeepsPlanAndAppendsSegment(t *testing.T) {
	full := segmentStageConversation()
	providerStub := &fakeProvider{responses: []provider.ChatResponse{
		retryEmptyReply(),
		summaryResponse("appended facts"),
	}}
	state := stateFromMessages(full)
	req := segmentedCompactionRequest(providerStub, segmentedCompactionPolicy())
	req.Tools = []provider.ToolSpec{{Type: "function", Function: provider.ToolFunctionSpec{Name: "read", Description: "Read files", Parameters: map[string]any{"type": "object"}}}}
	req.PromptCacheKey = "cache-key"
	req.TransportSession = "transport-session"
	req.ResolvedModel.Params = map[string]any{"temperature": 0.2}
	req.ResolvedModel.ExtraParams = map[string]any{"top_k": "main"}
	archive := &fakeHistoryArchive{note: "[steiner:history] archived"}
	req.HistoryArchive = archive
	req.CompactionLogPath = filepath.Join(t.TempDir(), "compaction.log")
	runner := &Runner{}
	applied, compacted, _, err := runner.compactConversationForBudgetWithSteering(context.Background(), req, &state, 1, nil, map[string]bool{}, new(int), "")
	if err != nil || !applied || !compacted {
		t.Fatalf("compaction applied=%t compacted=%t error=%v, want appended retry", applied, compacted, err)
	}
	if len(providerStub.requests) != 2 {
		t.Fatalf("ChatCompletion calls = %d, want 2", len(providerStub.requests))
	}
	first, retry := providerStub.requests[0], providerStub.requests[1]
	if len(first.Tools) != 1 || first.Tools[0].Function.Name != "read" {
		t.Fatalf("first request tools = %+v, want the read tool", first.Tools)
	}
	if first.PromptCacheKey != "cache-key" || first.Params["temperature"] != 0.2 || first.ExtraParams["top_k"] != "main" {
		t.Fatalf("first request identity = key %q params %v extra %v, want the run's cache key and model params", first.PromptCacheKey, first.Params, first.ExtraParams)
	}
	firstHead, retryHead := first, retry
	firstHead.Messages, retryHead.Messages = nil, nil
	firstV, retryV := reflect.ValueOf(firstHead), reflect.ValueOf(retryHead)
	for i := range firstV.NumField() {
		// The raw estimate is per-call estimator metadata, never wire payload.
		if name := firstV.Type().Field(i).Name; name != "RawPromptTokenEstimate" && !reflect.DeepEqual(firstV.Field(i).Interface(), retryV.Field(i).Interface()) {
			t.Errorf("retry field %s differs from the first call, want it identical", name)
		}
	}
	if len(first.Messages) != len(retry.Messages) {
		t.Fatalf("retry messages = %d, want %d: the retry must not add a message", len(retry.Messages), len(first.Messages))
	}
	last := len(first.Messages) - 1
	for i := 0; i < last; i++ {
		if !reflect.DeepEqual(retry.Messages[i], first.Messages[i]) {
			t.Fatalf("retry message %d differs from the first request, want the source unchanged", i)
		}
	}
	if first.Messages[last].Content != appendInstructionLiteral {
		t.Fatalf("first instruction = %q, want append instruction %q", first.Messages[last].Content, appendInstructionLiteral)
	}
	if got, want := retry.Messages[last].Content, appendInstructionLiteral+"\n\n"+retrySteeringLiteral; got != want {
		t.Fatalf("retry instruction = %q, want the append instruction with steering appended %q", got, want)
	}
	latest := state.Lineage.Generations[len(state.Lineage.Generations)-1]
	if len(latest.SummaryPrefix) != 4 {
		t.Fatalf("adopted prefix = %+v, want two prior segments, segment 3 and a tail", latest.SummaryPrefix)
	}
	if got, want := mustJSON(t, latest.SummaryPrefix[:2]), mustJSON(t, full[:2]); !bytes.Equal(got, want) {
		t.Fatalf("earlier segments = %s, want byte-identical %s", got, want)
	}
	segment := latest.SummaryPrefix[2]
	if segment.Segment == nil || segment.Segment.Sequence != 3 || segment.Segment.SourceMessageCount != 2 {
		t.Fatalf("appended segment metadata = %+v, want sequence 3 and count 2", segment.Segment)
	}
	if want := segmentHeader(3) + "appended facts"; segment.Content != want {
		t.Fatalf("appended segment content = %q, want %q", segment.Content, want)
	}
	if !sameMessages(latest.Messages, full[5:]) {
		t.Fatalf("retained suffix = %#v, want the untouched recent turns %#v", latest.Messages, full[5:])
	}
	if len(archive.notes) != 1 || len(archive.appends) != 1 {
		t.Fatalf("archive Note calls = %d Append calls = %d, want one Note and one adoption Append", len(archive.notes), len(archive.appends))
	}
	wantArchive := stripRequestBlocks(full[2:5])
	if !sameMessages(archive.notes[0], wantArchive) || !sameMessages(archive.appends[0], wantArchive) {
		t.Fatalf("archive Note input=%#v Append input=%#v, want the append source %#v", archive.notes[0], archive.appends[0], wantArchive)
	}
	lines := segmentDecisionLines(t, req.CompactionLogPath)
	wantLine := "segment_decision action=append reason=append sequence=3"
	if len(lines) != 1 || !strings.HasPrefix(lines[0], wantLine) {
		t.Fatalf("segment decisions = %q, want exactly one append decision %q", lines, wantLine)
	}
}

func TestSegmentedEmptySourceRetryMakesOnlyOneRetryCall(t *testing.T) {
	state := plainFallbackState()
	candidate, ok := selectCompactionCandidate(state.Lineage, nil)
	if !ok {
		t.Fatal("selectCompactionCandidate() ok = false, want true")
	}
	providerStub := &fakeProvider{responses: []provider.ChatResponse{retryEmptyReply(), summaryResponse("plain retry summary")}}
	req := segmentedCompactionRequest(providerStub, segmentedCompactionPolicy())
	outcome, err := summarizeCompactor{}.Compact(context.Background(), req, state, 1, candidate, "")
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	if len(providerStub.requests) != 2 {
		t.Fatalf("summary calls = %d, want initial call and one retry", len(providerStub.requests))
	}
	if outcome.segmentDecision == nil || outcome.segmentDecision.Reason != segmentReasonEmptySource {
		t.Fatalf("adopted decision = %+v, want plain empty-source", outcome.segmentDecision)
	}
	prefix := outcome.State.Lineage.Generations[len(outcome.State.Lineage.Generations)-1].SummaryPrefix
	if len(prefix) != 1 || prefix[0].Segment != nil {
		t.Fatalf("adopted prefix = %+v, want one plain summary and no segment metadata", prefix)
	}
}

func TestSegmentedPlainEmptySourceDropsRequestBlockWithoutDeletingSummary(t *testing.T) {
	state := plainFallbackState()
	candidate, _ := selectCompactionCandidate(state.Lineage, nil)
	providerStub := oneSummaryProvider("plain body")
	req := segmentedCompactionRequest(providerStub, segmentedCompactionPolicy())
	outcome, err := summarizeCompactor{}.Compact(context.Background(), req, state, 1, candidate, "")
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	blockState := outcome.State.Clone()
	latest := &blockState.Lineage.Generations[len(blockState.Lineage.Generations)-1]
	latest.SummaryPrefix[0].Content = withRequestBlock("plain body", "old request")
	blockState.Conversation = blockState.Lineage.FullMessages()
	got, _, ok := dropPlainSegmentRequestBlock(blockState, withRequestBlock("plain body", "old request"))
	if !ok {
		t.Fatal("dropPlainSegmentRequestBlock() = false, want block removed")
	}
	prefix := got.Lineage.Generations[len(got.Lineage.Generations)-1].SummaryPrefix
	if len(prefix) != 1 || prefix[0].Content != "plain body" {
		t.Fatalf("plain summary prefix = %+v, want preserved summary without request block", prefix)
	}
}
