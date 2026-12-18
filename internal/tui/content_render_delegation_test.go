package tui

import (
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/evt"
)

func TestDelegationCompleteMetaIncludesOnlyStatusDurationAndCache(t *testing.T) {
	t.Parallel()
	dd := &delegationDisplayState{
		resultStatus:   "complete",
		turnCount:      4,
		toolCallCount:  12,
		tokenCount:     8123,
		elapsed:        "12.4s",
		cacheHitRate:   0.952,
		cacheHitOK:     true,
		advisorUse:     1,
		advisorMaxUses: 2,
	}

	got := delegationCompleteMeta(dd)
	want := []string{"complete", "cache 95.2%", "12.4s"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("delegationCompleteMeta() = %v, want %v", got, want)
	}
}

func TestDelegationCacheWaitingHeaderRendering(t *testing.T) {
	t.Parallel()
	buffer := &contentBuffer{styles: testStyles("#5599ff")}
	dd := &delegationDisplayState{
		status:            "active",
		cacheWaiting:      true,
		cacheWaitDeadline: nanoNow() + 9_600_000_000,
	}

	status, width := buffer.renderDelegationHeaderStatus(dd)
	if !strings.Contains(status, "⧖") {
		t.Fatalf("status = %q, want hourglass", status)
	}
	if width != 1 {
		t.Fatalf("status width = %d, want 1", width)
	}
	meta := buffer.renderDelegationHeaderMeta(dd)
	if !regexp.MustCompile(`\d+\.\ds`).MatchString(meta) {
		t.Fatalf("meta = %q, want countdown", meta)
	}
	if operation := buffer.renderDelegationHeaderOperation(dd, 80); !strings.Contains(operation, "waiting for cache warm-up…") {
		t.Fatalf("operation = %q, want cache warm-up text", operation)
	}

	dd.cacheWaiting = false
	dd.startTime = time.Now().Add(-2 * time.Second).UnixNano()
	status, _ = buffer.renderDelegationHeaderStatus(dd)
	if strings.Contains(status, "⧖") {
		t.Fatalf("status = %q after clear, still contains hourglass", status)
	}
	if !regexp.MustCompile(`\d+(ms|s|m\ds)`).MatchString(buffer.renderDelegationHeaderMeta(dd)) {
		t.Fatalf("meta after clear = %q, want elapsed", buffer.renderDelegationHeaderMeta(dd))
	}
}

func TestDelegationHeaderOperationNormalizesWhitespace(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		delegation delegationDisplayState
		width      int
		want       string
	}{
		{
			name: "advisor question",
			delegation: delegationDisplayState{
				isAdvisor:       true,
				advisorQuestion: "review\nthese\r\nfiles\rplease",
			},
			width: 80,
			want:  "review these files please",
		},
		{
			name: "specialist task preview fallback",
			delegation: delegationDisplayState{
				status:      "active",
				taskPreview: "inspect\nthis\tmodule",
			},
			width: 80,
			want:  "inspect this module",
		},
		{
			name: "literal backslash n preserved",
			delegation: delegationDisplayState{
				isAdvisor:       true,
				advisorQuestion: `keep literal\ntext`,
			},
			width: 80,
			want:  `keep literal\ntext`,
		},
		{
			name: "advisor question with files keeps suffix",
			delegation: delegationDisplayState{
				isAdvisor:       true,
				advisorQuestion: "50%\r100% x\ny",
				advisorFiles:    []string{"a.go", "b.go"},
			},
			width: 14,
			want:  "50%… · 2 files",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newTestBuffer(t)
			got := stripANSI(b.renderDelegationHeaderOperation(&tt.delegation, tt.width))
			if got != tt.want {
				t.Fatalf("header operation = %q, want %q", got, tt.want)
			}
			if strings.ContainsAny(got, "\r\n") {
				t.Fatalf("header operation = %q, contains a real line break", got)
			}
		})
	}
}

func TestDelegationHeaderOperationTruncatesAfterWhitespaceNormalization(t *testing.T) {
	t.Parallel()

	b := newTestBuffer(t)
	dd := &delegationDisplayState{
		isAdvisor:       true,
		advisorQuestion: "alpha\nbeta gamma",
	}
	got := stripANSI(b.renderDelegationHeaderOperation(dd, 12))
	if got != "alpha beta …" {
		t.Fatalf("header operation = %q, want %q", got, "alpha beta …")
	}
	if strings.ContainsAny(got, "\r\n") {
		t.Fatalf("header operation = %q, contains a real line break", got)
	}
}

func TestDelegationRowsAdvisorMultilineQuestionKeepsHeaderSingleLine(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	dd := &delegationDisplayState{
		isAdvisor:       true,
		advisorQuestion: "check\nthese\r\nchanges",
		collapsed:       true,
	}

	rows := b.delegationRows(dd, 80)
	var header string
	for _, row := range rows {
		if row.kind == delegationRowHeader {
			header = stripANSI(row.text)
			break
		}
	}
	if header == "" {
		t.Fatal("delegation rows contain no header")
	}
	if strings.ContainsAny(header, "\r\n") {
		t.Fatalf("header = %q, contains a real line break", header)
	}
	if !strings.Contains(header, "check these changes") {
		t.Fatalf("header = %q, want normalized advisor question", header)
	}
}

func TestDelegationCompleteMetaOmitsCacheHitRateWhenNotOK(t *testing.T) {
	t.Parallel()
	dd := &delegationDisplayState{
		resultStatus: "complete",
		elapsed:      "12.4s",
		cacheHitOK:   false,
	}

	got := delegationCompleteMeta(dd)
	want := []string{"complete", "12.4s"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("delegationCompleteMeta() = %v, want %v", got, want)
	}
}

func TestDelegationActiveHeaderMetaPlacesModelBeforeElapsed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		contextFill  float64
		outputTPS    float64
		wantSegments []string
		omitSegments []string
	}{
		{
			name:         "all active metadata",
			contextFill:  5.4,
			outputTPS:    42.1,
			wantSegments: []string{"ctx: 5%", "42.1 t/s", "gpt-x/high"},
		},
		{
			name:         "context without tps",
			contextFill:  5.4,
			wantSegments: []string{"ctx: 5%", "gpt-x/high"},
			omitSegments: []string{"t/s"},
		},
		{
			name:         "tps without context",
			outputTPS:    42.1,
			wantSegments: []string{"42.1 t/s", "gpt-x/high"},
			omitSegments: []string{"ctx:"},
		},
		{
			name:         "unknown context and tps",
			wantSegments: []string{"gpt-x/high"},
			omitSegments: []string{"ctx:", "t/s"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newTestBuffer(t)
			now := nanoNow()
			dd := &delegationDisplayState{
				status:         "active",
				modelName:      "gpt-x",
				reasoning:      "high",
				contextFillPct: tc.contextFill,
				outputTPS:      tc.outputTPS,
				startTime:      now - 10_900_000_000,
			}

			wantParts := append([]string(nil), tc.wantSegments...)
			wantParts = append(wantParts, formatElapsed(dd.startTime, now))
			status, _ := b.renderDelegationHeaderStatus(dd)
			statusGlyph := stripANSI(status)
			want := strings.Join(wantParts, " · ") + " " + statusGlyph
			meta := stripANSI(b.renderDelegationHeaderMeta(dd))
			if meta != want {
				t.Fatalf("meta = %q, want %q", meta, want)
			}
			if !strings.HasSuffix(meta, statusGlyph) {
				t.Fatalf("meta = %q, want status glyph %q last", meta, statusGlyph)
			}
			modelIndex := strings.Index(meta, "gpt-x/high")
			elapsedIndex := strings.Index(meta, wantParts[len(wantParts)-1])
			if modelIndex < 0 || elapsedIndex <= modelIndex {
				t.Fatalf("meta = %q, model must precede elapsed", meta)
			}
			for _, segment := range tc.omitSegments {
				if strings.Contains(meta, segment) {
					t.Errorf("meta = %q, contains omitted segment %q", meta, segment)
				}
			}
		})
	}
}

func TestDelegationHeaderMetaPlacesStatusGlyphLast(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	now := nanoNow()

	tests := []struct {
		name string
		dd   *delegationDisplayState
		want string
	}{
		{
			name: "complete meta body",
			dd:   &delegationDisplayState{status: "complete", elapsed: "12.4s"},
			want: "complete · 12.4s ✓",
		},
		{
			name: "complete without optional meta",
			dd:   &delegationDisplayState{status: "complete"},
			want: "complete ✓",
		},
		{
			name: "active body with cache and context",
			dd: &delegationDisplayState{
				status:         "active",
				cacheHitOK:     true,
				cacheHitRate:   0.961,
				contextFillPct: 12,
				modelName:      "opus-4",
				startTime:      now - 12_400_000_000,
			},
			want: "cache 96.1% · ctx: 12% · opus-4 · 12s ⠋",
		},
		{
			name: "empty meta body is glyph alone",
			dd:   &delegationDisplayState{status: "active"},
			want: "⠋",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := stripANSI(b.renderDelegationHeaderMeta(tc.dd)); got != tc.want {
				t.Fatalf("meta = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRenderDelegationHeaderOperationKeepsFullWidth guards the header width
// arithmetic: the status glyph lives inside the meta block, so its width must
// not be subtracted from the operation budget a second time.
func TestRenderDelegationHeaderOperationKeepsFullWidth(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	dd := &delegationDisplayState{
		agentID:          "e1",
		toolLabel:        "code",
		status:           "complete",
		elapsed:          "12.4s",
		currentOperation: "abcdefghij",
	}

	// 9 (identity) + 1 + 10 (operation) + 1 (padding) + 18 (meta) = 39.
	header := stripANSI(b.renderDelegationHeader(dd, 39))
	want := "▾ code e1 abcdefghij complete · 12.4s ✓"
	if header != want {
		t.Fatalf("header = %q, want %q", header, want)
	}
}

func TestDelegationCompleteMetaOrdersModelCacheAndElapsed(t *testing.T) {
	t.Parallel()
	dd := &delegationDisplayState{
		resultStatus: "complete",
		modelName:    "gpt-x",
		reasoning:    "high",
		cacheHitRate: 0.952,
		cacheHitOK:   true,
		elapsed:      "12.4s",
	}

	got := delegationCompleteMeta(dd)
	want := []string{"complete", "gpt-x/high", "cache 95.2%", "12.4s"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("delegationCompleteMeta() = %v, want %v", got, want)
	}
}

func TestDelegationBudgetMetaOrdersModelBeforeAdvisorUse(t *testing.T) {
	t.Parallel()
	dd := &delegationDisplayState{
		isAdvisor:      true,
		modelName:      "gpt-x",
		reasoning:      "high",
		advisorUse:     1,
		advisorMaxUses: 2,
	}

	got := delegationBudgetMeta(dd)
	want := []string{"budget exhausted", "gpt-x/high", "1/2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("delegationBudgetMeta() = %v, want %v", got, want)
	}
}

func TestDelegationFailedMetaOrdersModelBeforeElapsed(t *testing.T) {
	t.Parallel()
	dd := &delegationDisplayState{
		modelName: "gpt-x",
		reasoning: "high",
		elapsed:   "12.4s",
	}

	got := delegationFailedMeta(dd)
	want := []string{"failed", "gpt-x/high", "12.4s"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("delegationFailedMeta() = %v, want %v", got, want)
	}
}

func TestDelegationHeaderMetaOmitsModelWhenModelNameEmpty(t *testing.T) {
	t.Parallel()
	b := newTestBuffer(t)
	dd := &delegationDisplayState{
		status:    "active",
		reasoning: "high",
		startTime: nanoNow() - 10_000_000_000,
	}

	meta := b.renderDelegationHeaderMeta(dd)
	if strings.Contains(meta, "high") || strings.Contains(meta, "/high") {
		t.Fatalf("meta = %q, contains model/effort without model", meta)
	}
}

func TestFormatTokenPair(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		input, output int
		want          string
	}{
		{name: "zero", input: 0, output: 0, want: "0 in / 0 out"},
		{name: "zero input", input: 0, output: 15000, want: "0 in / 15k out"},
		{name: "compact thousands", input: 15000, output: 15900, want: "15k in / 16k out"},
		{name: "compact millions", input: 2_000_000, output: 1234, want: "2.0m in / 1.2k out"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := formatTokenPair(tc.input, tc.output); got != tc.want {
				t.Errorf("formatTokenPair(%d, %d) = %q, want %q", tc.input, tc.output, got, tc.want)
			}
		})
	}
}

func TestRenderDelegationGroupSegmentRendersBothEntriesWithDivider(t *testing.T) {
	t.Parallel()
	useTrueColor(t)
	buffer := &contentBuffer{
		segments:      make([]contentSegment, 0),
		collapseState: make(map[int]bool),
		styles:        testStyles("#5599ff"),
	}

	// Create a group segment with 2 entries
	dd1 := &delegationDisplayState{
		agentID:       "child-1",
		toolLabel:     "code",
		taskPreview:   "first task",
		status:        "complete",
		collapsed:     true,
		resultStatus:  "complete",
		turnCount:     1,
		tokenCount:    100,
		toolCallCount: 0,
		elapsed:       "1.0s",
	}
	dd2 := &delegationDisplayState{
		agentID:       "child-2",
		toolLabel:     "code",
		taskPreview:   "second task",
		status:        "complete",
		collapsed:     true,
		resultStatus:  "complete",
		turnCount:     1,
		tokenCount:    100,
		toolCallCount: 0,
		elapsed:       "1.0s",
	}

	group := &delegationGroupSegment{
		entries: []*delegationDisplayState{dd1, dd2},
	}

	seg := contentSegment{
		kind:           segmentDelegationGroup,
		delegGroupData: group,
	}

	rendered := buffer.renderDelegationGroupSegment(seg, 50)
	if rendered == "" {
		t.Fatalf("rendered output is empty")
	}

	// Should contain both agent IDs
	if !strings.Contains(rendered, "child-1") {
		t.Errorf("rendered output missing first agent: %q", rendered)
	}
	if !strings.Contains(rendered, "child-2") {
		t.Errorf("rendered output missing second agent: %q", rendered)
	}

	// Should have exactly one top border and one bottom border (wrapped once)
	lines := strings.Split(strings.TrimSuffix(rendered, "\n"), "\n")
	if len(lines) < 4 {
		t.Errorf("rendered lines = %d, want at least 4 (top, entry1, divider, entry2, bottom)", len(lines))
	}
}

func TestRenderDelegationGroupSegmentWithMixedLabelUsesDefaultBorder(t *testing.T) {
	t.Parallel()
	useTrueColor(t)
	buffer := &contentBuffer{
		segments:      make([]contentSegment, 0),
		collapseState: make(map[int]bool),
		styles:        testStyles("#5599ff"),
	}

	// Create entries with different toolLabels
	dd1 := &delegationDisplayState{
		agentID:     "child-1",
		toolLabel:   "explore",
		taskPreview: "first",
		status:      "complete",
		collapsed:   true,
	}
	dd2 := &delegationDisplayState{
		agentID:     "child-2",
		toolLabel:   "implement",
		taskPreview: "second",
		status:      "complete",
		collapsed:   true,
	}

	group := &delegationGroupSegment{
		entries: []*delegationDisplayState{dd1, dd2},
	}

	seg := contentSegment{
		kind:           segmentDelegationGroup,
		delegGroupData: group,
	}

	// The delegationGroupBorderLabel function should return "" for mixed labels
	label := delegationGroupBorderLabel(group)
	if label != "" {
		t.Fatalf("mixed label group returned %q, want empty string", label)
	}

	// Render and verify it uses the default border style
	rendered := buffer.renderDelegationGroupSegment(seg, 50)
	if rendered == "" {
		t.Fatalf("rendered output is empty")
	}
	// Just verify it renders without error and contains entries
	if !strings.Contains(rendered, "child-1") || !strings.Contains(rendered, "child-2") {
		t.Errorf("rendered output missing entries: %q", rendered)
	}
}

func TestRenderDelegationBriefBodyIncludesAllFields(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		briefObjective:       "implement feature",
		briefContext:         "background info",
		briefDeliverable:     "working code",
		briefConstraints:     []string{"no breaking changes", "use Go 1.25"},
		briefSuccessCriteria: []string{"tests pass"},
		briefChecks:          []string{"go test ./...", "go vet ./..."},
	}

	lines := buffer.renderDelegationBriefBody(dd, 80)
	if len(lines) == 0 {
		t.Fatal("renderDelegationBriefBody returned no lines")
	}

	text := strings.Join(lines, "\n")
	if !strings.Contains(text, "Objective") {
		t.Error("brief body missing 'Objective' label")
	}
	if !strings.Contains(text, "Context") {
		t.Error("brief body missing 'Context' label")
	}
	if !strings.Contains(text, "Deliverable") {
		t.Error("brief body missing 'Deliverable' label")
	}
	if !strings.Contains(text, "Constraints") {
		t.Error("brief body missing 'Constraints' label")
	}
	if !strings.Contains(text, "Success criteria") {
		t.Error("brief body missing 'Success criteria' label")
	}
	if !strings.Contains(text, "Checks") {
		t.Error("brief body missing 'Checks' label")
	}
	if !strings.Contains(text, "no breaking changes") {
		t.Error("brief body missing constraint text")
	}
	if !strings.Contains(text, "tests pass") {
		t.Error("brief body missing success criteria text")
	}
}

func TestRenderDelegationBriefBodyContextFromBetweenObjectiveAndContext(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		briefObjective:   "implement feature",
		briefContextFrom: []string{"child-1", "child-2"},
		briefContext:     "background info",
	}

	lines := buffer.renderDelegationBriefBody(dd, 80)
	labels := make(map[string]int, len(lines))
	for i, line := range lines {
		labels[strings.TrimSpace(stripANSI(line))] = i
	}

	objective, okObj := labels["Objective"]
	contextFrom, okFrom := labels["Context From"]
	context, okCtx := labels["Context"]
	if !okObj || !okFrom || !okCtx {
		t.Fatalf("brief body labels = %v, want Objective, Context From, and Context", labels)
	}
	if objective >= contextFrom || contextFrom >= context {
		t.Fatalf("label order = objective %d, context from %d, context %d; want Objective before Context From before Context", objective, contextFrom, context)
	}
}

func TestRenderDelegationBriefBodyContextFromJoinsIDs(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		briefObjective:   "implement feature",
		briefContextFrom: []string{"child-1", "child-2"},
	}

	plain := stripANSI(strings.Join(buffer.renderDelegationBriefBody(dd, 80), "\n"))
	if !strings.Contains(plain, "child-1, child-2") {
		t.Fatalf("brief body = %q, want ids joined by comma-space", plain)
	}
}

func TestRenderDelegationBriefBodyOmitsEmptyContextFrom(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{briefObjective: "task"}

	plain := stripANSI(strings.Join(buffer.renderDelegationBriefBody(dd, 80), "\n"))
	if strings.Contains(plain, "Context From") {
		t.Fatalf("brief body = %q, want no Context From section", plain)
	}
}

func TestRenderDelegationBriefBodyWorktreeFromAfterContextFrom(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		briefObjective:    "implement feature",
		briefContextFrom:  []string{"child-1"},
		briefWorktreeFrom: "child-2",
		briefContext:      "background info",
	}

	lines := buffer.renderDelegationBriefBody(dd, 80)
	labels := make(map[string]int, len(lines))
	for i, line := range lines {
		labels[strings.TrimSpace(stripANSI(line))] = i
	}

	contextFrom, okFrom := labels["Context From"]
	worktreeFrom, okWorktree := labels["Worktree From"]
	context, okCtx := labels["Context"]
	if !okFrom || !okWorktree || !okCtx {
		t.Fatalf("brief body labels = %v, want Context From, Worktree From, and Context", labels)
	}
	if contextFrom >= worktreeFrom || worktreeFrom >= context {
		t.Fatalf("label order = context from %d, worktree from %d, context %d; want Context From before Worktree From before Context", contextFrom, worktreeFrom, context)
	}
}

func TestRenderDelegationBriefBodyWorktreeFromRendersID(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		briefObjective:    "implement feature",
		briefWorktreeFrom: "child-2",
	}

	plain := stripANSI(strings.Join(buffer.renderDelegationBriefBody(dd, 80), "\n"))
	if !strings.Contains(plain, "child-2") {
		t.Fatalf("brief body = %q, want the worktree_from ID", plain)
	}
}

func TestRenderDelegationBriefBodyOmitsEmptyWorktreeFrom(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		briefObjective:   "task",
		briefContextFrom: []string{"child-1"},
	}

	plain := stripANSI(strings.Join(buffer.renderDelegationBriefBody(dd, 80), "\n"))
	if strings.Contains(plain, "Worktree From") {
		t.Fatalf("brief body = %q, want no Worktree From section", plain)
	}
}

func TestApplyStructuredBriefPopulatesWorktreeFrom(t *testing.T) {
	t.Parallel()

	dd := &delegationDisplayState{}
	dd.applyStructuredBrief(delegation.StructuredDelegateBrief{
		Objective:    "task",
		WorktreeFrom: "child-2",
	})

	if dd.briefWorktreeFrom != "child-2" {
		t.Fatalf("briefWorktreeFrom = %q, want child-2", dd.briefWorktreeFrom)
	}
}

func TestCollapsedDelegationPreviewIgnoresContextFrom(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		agentID:          "child-1",
		agentType:        "explore",
		status:           "active",
		promptText:       "do the thing",
		promptCollapsed:  true,
		briefObjective:   "do the thing",
		briefContextFrom: []string{"child-1", "child-2"},
	}

	var previews []string
	for _, row := range buffer.delegationRows(dd, 80) {
		if row.kind == delegationRowPromptBody {
			previews = append(previews, strings.TrimSpace(stripANSI(row.text)))
		}
	}
	if len(previews) != 1 || previews[0] != "do the thing" {
		t.Fatalf("collapsed prompt preview = %v, want [\"do the thing\"]", previews)
	}
}

func TestDelegationCardContextFromRenderedFromToolCallStarted(t *testing.T) {
	t.Parallel()

	m := newIdentityTestModel()
	m.content.styles = testStyles("#5599ff")
	start := evt.NewToolCallStartedEvent(1, "sub_agent", "cf-call", map[string]any{
		"type":         "explore",
		"objective":    "inspect the parser",
		"context":      "background info",
		"context_from": []any{" child-2 ", "child-1"},
	})
	m.applyEvent(start)
	occ := evt.DelegationOccurrence{CallID: "cf-call", BatchID: "batch", AgentID: "child-x"}
	m.applyEvent(evt.NewDelegationAcceptedEvent(occ, "explore"))
	m.applyEvent(evt.NewDelegationStartedEvent(occ, "inspect the parser", "", "explore"))

	loc, ok := m.content.activeDelegations["child-x"]
	if !ok || loc.dd == nil {
		t.Fatalf("child card missing after replay: %#v", loc)
	}
	loc.dd.collapsed = false

	var previews []string
	for _, row := range m.content.delegationRows(loc.dd, 80) {
		if row.kind == delegationRowPromptBody {
			previews = append(previews, strings.TrimSpace(stripANSI(row.text)))
		}
	}
	if len(previews) != 1 || previews[0] != "inspect the parser" {
		t.Fatalf("collapsed prompt preview = %v, want the objective only", previews)
	}

	loc.dd.promptCollapsed = false
	var body []string
	for _, row := range m.content.delegationRows(loc.dd, 80) {
		if row.kind == delegationRowPromptBody {
			body = append(body, strings.TrimSpace(stripANSI(row.text)))
		}
	}
	index := func(label string) int {
		for i, line := range body {
			if line == label {
				return i
			}
		}
		return -1
	}
	objective, contextFrom, context := index("Objective"), index("Context From"), index("Context")
	if objective < 0 || contextFrom < 0 || context < 0 {
		t.Fatalf("expanded prompt body = %v, want Objective, Context From, and Context", body)
	}
	if objective >= contextFrom || contextFrom >= context {
		t.Fatalf("label order = objective %d, context from %d, context %d; want Objective before Context From before Context", objective, contextFrom, context)
	}
	if !strings.Contains(strings.Join(body, "\n"), "child-2, child-1") {
		t.Fatalf("expanded prompt body = %v, want trimmed ids joined by comma-space", body)
	}
}

// singleDelegationCard returns the only delegation card in the buffer, failing
// the test when an event sequence produced a duplicate or missing card.
func singleDelegationCard(t *testing.T, b *contentBuffer) *delegationDisplayState {
	t.Helper()
	var cards []*delegationDisplayState
	for _, seg := range b.segments {
		if seg.kind == segmentDelegation && seg.delegData != nil {
			cards = append(cards, seg.delegData)
		}
	}
	if len(cards) != 1 {
		t.Fatalf("delegation cards = %d, want exactly 1", len(cards))
	}
	return cards[0]
}

// expandedPromptBody expands the card and returns its rendered prompt body.
func expandedPromptBody(t *testing.T, b *contentBuffer, dd *delegationDisplayState) []string {
	t.Helper()
	dd.collapsed = false
	dd.promptCollapsed = false
	var body []string
	for _, row := range b.delegationRows(dd, 80) {
		if row.kind == delegationRowPromptBody {
			body = append(body, strings.TrimSpace(stripANSI(row.text)))
		}
	}
	return body
}

// assertContextFromRow asserts the expanded body places the inherited IDs
// between Objective and Context and renders them exactly once.
func assertContextFromRow(t *testing.T, body []string, wantIDs string) {
	t.Helper()
	index := func(label string) int {
		for i, line := range body {
			if line == label {
				return i
			}
		}
		return -1
	}
	objective, contextFrom, context := index("Objective"), index("Context From"), index("Context")
	if objective < 0 || contextFrom < 0 || context < 0 {
		t.Fatalf("expanded prompt body = %v, want Objective, Context From, and Context", body)
	}
	if objective >= contextFrom || contextFrom >= context {
		t.Fatalf("label order = objective %d, context from %d, context %d; want Objective before Context From before Context", objective, contextFrom, context)
	}
	if plain := strings.Join(body, "\n"); strings.Count(plain, wantIDs) != 1 {
		t.Fatalf("expanded prompt body = %v, want %q exactly once", body, wantIDs)
	}
}

func TestDelegationCardContextFromQueuedEventPath(t *testing.T) {
	t.Parallel()

	m := newIdentityTestModel()
	m.content.styles = testStyles("#5599ff")
	args := map[string]any{
		"type":         "explore",
		"objective":    "inspect the parser",
		"context":      "background info",
		"context_from": []any{" child-2 ", "child-1"},
	}

	m.applyEvent(evt.NewToolCallQueuedEvent(1, "sub_agent", "cf-queued", args))
	queued := singleDelegationCard(t, &m.content)
	if !queued.queuedForSlot {
		t.Fatal("queuedForSlot = false after queued event, want true")
	}
	assertContextFromRow(t, expandedPromptBody(t, &m.content, queued), "child-2, child-1")

	m.applyEvent(evt.NewToolCallStartedEvent(1, "sub_agent", "cf-queued", args))
	started := singleDelegationCard(t, &m.content)
	if started != queued {
		t.Fatalf("card after start = %p, want the queued card %p", started, queued)
	}
	if started.queuedForSlot {
		t.Fatal("queuedForSlot = true after start, want false")
	}
	assertContextFromRow(t, expandedPromptBody(t, &m.content, started), "child-2, child-1")
}

func TestDelegationCardContextFromLateBindAfterDelegationStarted(t *testing.T) {
	t.Parallel()

	m := newIdentityTestModel()
	m.content.styles = testStyles("#5599ff")
	occ := evt.DelegationOccurrence{CallID: "cf-late", BatchID: "batch", AgentID: "child-late"}
	m.applyEvent(evt.NewDelegationStartedEvent(occ, "inspect the parser", "", "explore"))

	pending := singleDelegationCard(t, &m.content)
	before := expandedPromptBody(t, &m.content, pending)
	if strings.Contains(strings.Join(before, "\n"), "Context From") {
		t.Fatalf("prompt body before parent call = %v, want no Context From", before)
	}

	m.applyEvent(evt.NewToolCallStartedEvent(1, "sub_agent", "cf-late", map[string]any{
		"type":         "explore",
		"objective":    "inspect the parser",
		"context":      "background info",
		"context_from": []any{"child-9", "child-8"},
	}))

	bound := singleDelegationCard(t, &m.content)
	if bound != pending {
		t.Fatalf("card after late bind = %p, want the lifecycle card %p", bound, pending)
	}
	assertContextFromRow(t, expandedPromptBody(t, &m.content, bound), "child-9, child-8")
}

func TestDelegationCardContextFromMalformedArgumentsOmitRow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		contextFrom any
	}{
		{name: "non-array", contextFrom: "child-1"},
		{name: "non-string element", contextFrom: []any{"child-1", 7}},
		{name: "blank id", contextFrom: []any{"child-1", "  "}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m := newIdentityTestModel()
			m.content.styles = testStyles("#5599ff")
			m.applyEvent(evt.NewToolCallStartedEvent(1, "sub_agent", "cf-bad", map[string]any{
				"type":         "explore",
				"objective":    "inspect the parser",
				"context":      "background info",
				"deliverable":  "a report",
				"context_from": tc.contextFrom,
			}))

			card := singleDelegationCard(t, &m.content)
			plain := strings.Join(expandedPromptBody(t, &m.content, card), "\n")
			if strings.Contains(plain, "Context From") {
				t.Fatalf("expanded prompt body = %q, want no Context From row", plain)
			}
			for _, label := range []string{"Objective", "Context", "Deliverable"} {
				if !strings.Contains(plain, label) {
					t.Fatalf("expanded prompt body = %q, want %s section", plain, label)
				}
			}
		})
	}
}

// assertWorktreeFromRow asserts the expanded body places Worktree From between
// Objective and Context and renders the source ID exactly once.
func assertWorktreeFromRow(t *testing.T, body []string, wantID string) {
	t.Helper()
	index := func(label string) int {
		for i, line := range body {
			if line == label {
				return i
			}
		}
		return -1
	}
	objective, worktreeFrom, context := index("Objective"), index("Worktree From"), index("Context")
	if objective < 0 || worktreeFrom < 0 || context < 0 {
		t.Fatalf("expanded prompt body = %v, want Objective, Worktree From, and Context", body)
	}
	if objective >= worktreeFrom || worktreeFrom >= context {
		t.Fatalf("label order = objective %d, worktree from %d, context %d; want Objective before Worktree From before Context", objective, worktreeFrom, context)
	}
	if plain := strings.Join(body, "\n"); strings.Count(plain, wantID) != 1 {
		t.Fatalf("expanded prompt body = %v, want %q exactly once", body, wantID)
	}
}

func TestDelegationCardWorktreeFromEventPaths(t *testing.T) {
	t.Parallel()

	args := map[string]any{
		"type":          "explore",
		"objective":     "inspect the parser",
		"context":       "background info",
		"worktree_from": " child-2 ",
	}
	occ := evt.DelegationOccurrence{CallID: "wf-call", BatchID: "batch", AgentID: "child-x"}
	tests := []struct {
		name       string
		events     []evt.Event
		queuedPath bool
	}{
		{
			name:   "started",
			events: []evt.Event{evt.NewToolCallStartedEvent(1, "sub_agent", "wf-call", args)},
		},
		{
			name: "queued then started",
			events: []evt.Event{
				evt.NewToolCallQueuedEvent(1, "sub_agent", "wf-call", args),
				evt.NewToolCallStartedEvent(1, "sub_agent", "wf-call", args),
			},
			queuedPath: true,
		},
		{
			name: "late bind after delegation started",
			events: []evt.Event{
				evt.NewDelegationStartedEvent(occ, "inspect the parser", "", "explore"),
				evt.NewToolCallStartedEvent(1, "sub_agent", "wf-call", args),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m := newIdentityTestModel()
			m.content.styles = testStyles("#5599ff")
			var queued *delegationDisplayState
			for i, event := range tc.events {
				m.applyEvent(event)
				if i == 0 && tc.queuedPath {
					queued = singleDelegationCard(t, &m.content)
					if !queued.queuedForSlot {
						t.Fatal("queuedForSlot = false after queued event, want true")
					}
					assertWorktreeFromRow(t, expandedPromptBody(t, &m.content, queued), "child-2")
				}
			}
			card := singleDelegationCard(t, &m.content)
			if queued != nil && card != queued {
				t.Fatalf("card after start = %p, want the queued card %p", card, queued)
			}
			if card.queuedForSlot {
				t.Fatal("queuedForSlot = true after start, want false")
			}
			assertWorktreeFromRow(t, expandedPromptBody(t, &m.content, card), "child-2")
		})
	}
}

func TestDelegationCardWorktreeFromMissingOrMalformedOmitRow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		worktreeFrom any
	}{
		{name: "absent"},
		{name: "blank", worktreeFrom: "  "},
		{name: "non-string", worktreeFrom: 7},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m := newIdentityTestModel()
			m.content.styles = testStyles("#5599ff")
			args := map[string]any{
				"type":      "explore",
				"objective": "inspect the parser",
				"context":   "background info",
			}
			if tc.worktreeFrom != nil {
				args["worktree_from"] = tc.worktreeFrom
			}
			m.applyEvent(evt.NewToolCallStartedEvent(1, "sub_agent", "wf-bad", args))

			card := singleDelegationCard(t, &m.content)
			plain := strings.Join(expandedPromptBody(t, &m.content, card), "\n")
			if strings.Contains(plain, "Worktree From") {
				t.Fatalf("expanded prompt body = %q, want no Worktree From row", plain)
			}
			for _, label := range []string{"Objective", "Context"} {
				if !strings.Contains(plain, label) {
					t.Fatalf("expanded prompt body = %q, want %s section", plain, label)
				}
			}
		})
	}
}

// promptBodyRows returns the rendered prompt body rows without expanding them,
// so a collapsed prompt contributes its preview line.
func promptBodyRows(b *contentBuffer, dd *delegationDisplayState) []string {
	var body []string
	for _, row := range b.delegationRows(dd, 80) {
		if row.kind == delegationRowPromptBody {
			body = append(body, strings.TrimSpace(stripANSI(row.text)))
		}
	}
	return body
}

func TestFollowUpCardExpandedPromptShowsMessageAndContextFrom(t *testing.T) {
	t.Parallel()

	m := newIdentityTestModel()
	m.content.styles = testStyles("#5599ff")
	m.applyEvent(evt.NewToolCallStartedEvent(1, "follow_up", "fu-call", map[string]any{
		"agent_id":     "child-target",
		"message":      "add the missing tests",
		"context_from": []any{" child-2 ", "child-1"},
		"group":        "shared-batch",
	}))

	card := singleDelegationCard(t, &m.content)
	body := expandedPromptBody(t, &m.content, card)
	plain := strings.Join(body, "\n")
	for _, want := range []string{"Message", "add the missing tests", "Context From", "child-2, child-1"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("expanded prompt body = %q, want %q", plain, want)
		}
	}
	for _, unwanted := range []string{"Objective", "child-target", "Group", "shared-batch"} {
		if strings.Contains(plain, unwanted) {
			t.Fatalf("expanded prompt body = %q, want no %q", plain, unwanted)
		}
	}
	message, from := -1, -1
	for i, line := range body {
		switch line {
		case "Message":
			message = i
		case "Context From":
			from = i
		}
	}
	if message < 0 || from < 0 || message >= from {
		t.Fatalf("prompt body = %q, want Message before Context From", body)
	}
}

func TestFollowUpCardCollapsedPreviewShowsMessageOnly(t *testing.T) {
	t.Parallel()

	m := newIdentityTestModel()
	m.content.styles = testStyles("#5599ff")
	m.applyEvent(evt.NewToolCallStartedEvent(1, "follow_up", "fu-call", map[string]any{
		"agent_id":     "child-target",
		"message":      "add the missing tests",
		"context_from": []any{"child-2", "child-1"},
	}))

	card := singleDelegationCard(t, &m.content)
	if !card.promptCollapsed {
		t.Fatal("promptCollapsed = false for a new follow_up card, want true")
	}
	card.collapsed = false
	previews := promptBodyRows(&m.content, card)
	if len(previews) != 1 || previews[0] != "add the missing tests" {
		t.Fatalf("collapsed prompt preview = %v, want the message only", previews)
	}
}

func TestFollowUpCardOmitsMalformedContextFrom(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		contextFrom any
	}{
		{name: "absent", contextFrom: nil},
		{name: "empty", contextFrom: []any{}},
		{name: "non-array", contextFrom: "child-1"},
		{name: "non-string element", contextFrom: []any{"child-1", 7}},
		{name: "blank id", contextFrom: []any{"child-1", "  "}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m := newIdentityTestModel()
			m.content.styles = testStyles("#5599ff")
			args := map[string]any{"agent_id": "child-target", "message": "add the missing tests"}
			if tc.contextFrom != nil {
				args["context_from"] = tc.contextFrom
			}
			m.applyEvent(evt.NewToolCallStartedEvent(1, "follow_up", "fu-bad", args))

			card := singleDelegationCard(t, &m.content)
			plain := strings.Join(expandedPromptBody(t, &m.content, card), "\n")
			if !strings.Contains(plain, "Message") {
				t.Fatalf("expanded prompt body = %q, want Message section", plain)
			}
			if strings.Contains(plain, "Context From") {
				t.Fatalf("expanded prompt body = %q, want no Context From section", plain)
			}
		})
	}
}

func TestFollowUpCardQueuedEventKeepsPromptAndTransitions(t *testing.T) {
	t.Parallel()

	args := map[string]any{
		"agent_id":     "child-target",
		"message":      "add the missing tests",
		"context_from": []any{" child-2 ", "child-1"},
		"group":        "shared-batch",
	}
	m := newIdentityTestModel()
	m.content.styles = testStyles("#5599ff")
	m.applyEvent(evt.NewToolCallQueuedEvent(1, "follow_up", "fu-queued", args))

	queued := singleDelegationCard(t, &m.content)
	if !queued.isFollowUp || !queued.queuedForSlot {
		t.Fatalf("queued card isFollowUp/queuedForSlot = %v/%v, want true/true", queued.isFollowUp, queued.queuedForSlot)
	}
	if queued.followUpAgentID != "" {
		t.Fatalf("followUpAgentID = %q while queued, want the header placeholder", queued.followUpAgentID)
	}
	queuedHeader := stripANSI(m.content.renderDelegationHeader(queued, 80))
	if !strings.Contains(queuedHeader, "pending") || strings.Contains(queuedHeader, "follow up") {
		t.Fatalf("queued header = %q, want the pending placeholder and no follow-up suffix", queuedHeader)
	}
	body := expandedPromptBody(t, &m.content, queued)
	plain := strings.Join(body, "\n")
	if !strings.Contains(plain, "Message") || !strings.Contains(plain, "child-2, child-1") {
		t.Fatalf("queued prompt body = %q, want Message and the context_from ids", plain)
	}
	for _, unwanted := range []string{"child-target", "Group", "shared-batch"} {
		if strings.Contains(plain, unwanted) {
			t.Fatalf("queued prompt body = %q, want no %q", plain, unwanted)
		}
	}

	m.applyEvent(evt.NewToolCallStartedEvent(1, "follow_up", "fu-queued", args))
	started := singleDelegationCard(t, &m.content)
	if started != queued {
		t.Fatalf("card after start = %p, want the queued card %p", started, queued)
	}
	if started.queuedForSlot {
		t.Fatal("queuedForSlot = true after start, want false")
	}
	startedHeader := stripANSI(m.content.renderDelegationHeader(started, 80))
	if !strings.Contains(startedHeader, "follow up child-target") {
		t.Fatalf("started header = %q, want the follow-up suffix", startedHeader)
	}
	if got := expandedPromptBody(t, &m.content, started); strings.Join(got, "\n") != plain {
		t.Fatalf("started prompt body = %q, want the queued body %q", got, body)
	}
}

func TestApplyFollowUpDisplayClearsStaleBriefState(t *testing.T) {
	t.Parallel()

	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		briefObjective:       "stale objective",
		briefContext:         "stale context",
		briefDeliverable:     "stale deliverable",
		briefConstraints:     []string{"constraint"},
		briefSuccessCriteria: []string{"criterion"},
		briefChecks:          []string{"check"},
		briefContextFrom:     []string{"child-9"},
		briefWorktreeFrom:    "child-8",
	}

	dd.applyFollowUpDisplay(delegation.FollowUpDisplay{Message: "carry on"}, "child-1")

	if dd.briefObjective != "" || dd.briefContext != "" || dd.briefDeliverable != "" ||
		len(dd.briefConstraints) != 0 || len(dd.briefSuccessCriteria) != 0 ||
		len(dd.briefChecks) != 0 || len(dd.briefContextFrom) != 0 || dd.briefWorktreeFrom != "" {
		t.Fatalf("brief state after follow_up display = %#v, want cleared", dd)
	}
	plain := strings.Join(promptBodyRows(buffer, dd), "\n")
	if !strings.Contains(plain, "Message") || strings.Contains(plain, "Objective") {
		t.Fatalf("prompt body = %q, want Message and no Objective", plain)
	}
}

func TestRenderDelegationBriefBodyOmitsEmptyFields(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)
	dd := &delegationDisplayState{
		briefObjective:   "task",
		briefContext:     "",
		briefDeliverable: "result",
		// empty slices are omitted
	}

	lines := buffer.renderDelegationBriefBody(dd, 80)
	text := strings.Join(lines, "\n")

	if strings.Contains(text, "Context") {
		t.Error("brief body should not include empty context label")
	}
	if !strings.Contains(text, "Objective") {
		t.Error("brief body should include objective")
	}
	if !strings.Contains(text, "Deliverable") {
		t.Error("brief body should include deliverable")
	}
}

func TestAdvisorStatsOnlyInFooterWhenTerminal(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)

	// Completed non-advisor delegation with advisor budget
	dd := &delegationDisplayState{
		isAdvisor:     false,
		status:        "complete",
		advisorBudget: 2,
		advisorUses:   1,
		advisorDenied: 0,
		modelName:     "gpt-x",
		turnCount:     1,
	}

	// Check header meta does NOT contain "advisor"
	headerMeta := buffer.renderDelegationHeaderMeta(dd)
	if strings.Contains(headerMeta, "advisor") {
		t.Errorf("header meta should not contain 'advisor', got %q", headerMeta)
	}

	// Check footer stats DO contain "Advisor:"
	stats := delegationStatsParts(buffer, dd)
	found := false
	for _, stat := range stats {
		if strings.Contains(stat, "Advisor:") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("footer stats should contain 'Advisor:', got %v", stats)
	}
}

func TestAdvisorStatsNotInFooterWhenActive(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)

	// Active non-advisor delegation with advisor budget
	dd := &delegationDisplayState{
		isAdvisor:     false,
		status:        "active",
		advisorBudget: 2,
		advisorUses:   1,
		advisorDenied: 0,
	}

	// Check footer stats do NOT yet contain "Advisor:"
	stats := delegationStatsParts(buffer, dd)
	for _, stat := range stats {
		if strings.Contains(stat, "Advisor:") {
			t.Errorf("active delegation footer should not contain 'Advisor:', got %v", stats)
		}
	}
}

func TestDelegationStatsCompactionsSegmentRules(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)

	tests := []struct {
		name string
		dd   *delegationDisplayState
		want bool
	}{
		{name: "sub-agent with compactions", dd: &delegationDisplayState{status: "complete", compactionCount: 2}, want: true},
		{name: "sub-agent with zero compactions", dd: &delegationDisplayState{status: "complete", compactionCount: 0}, want: false},
		{name: "advisor with compactions", dd: &delegationDisplayState{isAdvisor: true, status: "complete", compactionCount: 2}, want: false},
		{name: "active sub-agent with compactions", dd: &delegationDisplayState{status: "active", compactionCount: 2}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			found := false
			for _, part := range delegationStatsParts(buffer, tt.dd) {
				if strings.Contains(part, "Compactions:") {
					found = true
				}
			}
			if found != tt.want {
				t.Errorf("Compactions segment present = %v, want %v", found, tt.want)
			}
		})
	}
}

func TestRenderDelegationGroupSegmentShowsCompactionCount(t *testing.T) {
	t.Parallel()
	buffer := &contentBuffer{
		segments:      make([]contentSegment, 0),
		collapseState: make(map[int]bool),
		styles:        testStyles("#5599ff"),
	}

	dd := &delegationDisplayState{
		agentID:         "child-1",
		toolLabel:       "code",
		taskPreview:     "first task",
		status:          "complete",
		resultStatus:    "complete",
		turnCount:       1,
		tokenCount:      100,
		toolCallCount:   3,
		compactionCount: 2,
		elapsed:         "1.0s",
	}
	seg := contentSegment{
		kind:           segmentDelegationGroup,
		delegGroupData: &delegationGroupSegment{entries: []*delegationDisplayState{dd}},
	}

	rendered := stripANSI(buffer.renderDelegationGroupSegment(seg, 120))
	if !strings.Contains(rendered, "Compactions: 2") {
		t.Errorf("uncollapsed group entry missing compaction count:\n%s", rendered)
	}
}

func TestNonAdvisorBoxDoesNotRenderQuestionFiles(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)

	// Non-advisor delegation with advisor question/files (should be ignored)
	dd := &delegationDisplayState{
		isAdvisor:       false,
		collapsed:       false,
		advisorBudget:   2,
		advisorQuestion: "should not render",
		advisorFiles:    []string{"file1.go", "file2.go"},
	}

	rows, _ := buffer.delegationSectionRows(dd, 80)

	// Check that no question/files rows are rendered
	for _, row := range rows {
		if strings.Contains(row.text, "question") {
			t.Errorf("non-advisor box should not render question header")
		}
		if strings.Contains(row.text, "files") {
			t.Errorf("non-advisor box should not render files header")
		}
		if strings.Contains(row.text, "should not render") {
			t.Errorf("non-advisor box should not render advisor question text")
		}
		if strings.Contains(row.text, "file1.go") {
			t.Errorf("non-advisor box should not render advisor files")
		}
	}
}

func TestAdvisorBoxRendersQuestionFiles(t *testing.T) {
	t.Parallel()
	buffer := newTestBuffer(t)

	// Advisor delegation (should render question/files)
	dd := &delegationDisplayState{
		isAdvisor:       true,
		collapsed:       false,
		advisorQuestion: "what to check?",
		advisorFiles:    []string{"file1.go"},
	}

	rows, _ := buffer.delegationSectionRows(dd, 80)

	// Check that question/files rows ARE rendered for advisor
	questionFound := false
	filesFound := false
	for _, row := range rows {
		if strings.Contains(row.text, "question") {
			questionFound = true
		}
		if strings.Contains(row.text, "files") {
			filesFound = true
		}
	}
	if !questionFound {
		t.Error("advisor box should render question header")
	}
	if !filesFound {
		t.Error("advisor box should render files header")
	}
}

func TestTruncateRunesCJK(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		width int
		want  string
	}{
		{
			name:  "ASCII text with width 5",
			input: "hello",
			width: 5,
			want:  "hello",
		},
		{
			name:  "ASCII text truncated",
			input: "hello world",
			width: 5,
			want:  "hell…",
		},
		{
			name:  "CJK chars - 3 chars is 6 cells, truncate to 5 cells gives 2 CJK + ellipsis",
			input: "界界界",
			width: 5,
			want:  "界界…",
		},
		{
			name:  "CJK chars - single char is 2 cells, exact fit",
			input: "界",
			width: 2,
			want:  "界",
		},
		{
			name:  "CJK chars - two chars is 4 cells, truncate to 3 cells gives 1 CJK + ellipsis",
			input: "界界",
			width: 3,
			want:  "界…",
		},
		{
			name:  "mixed ASCII and CJK - 7 cells total, truncate to 6",
			input: "a界b界c",
			width: 6,
			want:  "a界b…",
		},
		{
			name:  "width less than 1",
			input: "hello",
			width: 0,
			want:  "",
		},
		{
			name:  "width 1 - only ellipsis fits",
			input: "hello",
			width: 1,
			want:  "…",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := truncateRunes(tt.input, tt.width)
			if got != tt.want {
				t.Errorf("truncateRunes(%q, %d) = %q, want %q", tt.input, tt.width, got, tt.want)
			}
		})
	}
}
