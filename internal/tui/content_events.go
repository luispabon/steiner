package tui

import (
	"strings"
	"time"

	"charm.land/glamour/v2"
	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tui/theme"
)

type contentSegmentKind int

const (
	segmentPlain contentSegmentKind = iota
	segmentAssistantMarkdown
	segmentApproval
	segmentTool
	segmentThinking
	segmentUser
	segmentUserMarkdown
	segmentThinkingBlock
	segmentToolCall
	segmentToolCallGroup
	segmentApprovalPill
	segmentCompactionBanner
	segmentSeparator
	segmentInterrupted
	segmentDelegation
	segmentDelegationGroup
	segmentStatus
	segmentImagesAttached
	segmentSubAgentsFinished
	segmentStrandedResults
	segmentNotice
	segmentReleaseNotes
)

type thinkingBlockData struct {
	collapsed bool   // default true
	body      string // full content
	streaming bool   // true while chunks are still arriving
	source    output.ChunkSource
}

type toolCallSegment struct {
	tool         string // "bash", "read", "mutate", "glob", "grep", etc.
	args         string // summarized args; truncated at render time to fit terminal width
	meta         string // "✓" or "✗" for finished calls
	bodyKind     string // "bash", "file", "glob", "grep", "json", "plain"
	body         string // raw result text
	callID       string // for matching started→finished
	collapsed    bool   // default true
	hasError     bool   // set when ToolCallFinished carries an error
	active       bool
	startTime    int64
	elapsed      string
	spinnerFrame int
	rawArgs      map[string]any
	preview      output.ToolPreview
	// approval state — embedded in the tool row instead of a sibling pill
	approvalPending        bool
	approvalResolved       bool
	approvalAccepted       bool
	approvalMode           string
	approvalPreview        string
	approvalKind           string // "path" or "mcp"
	approvalServer         string // MCP server name (empty for path)
	approvalMCPTool        string // MCP tool name (empty for path)
	approvalAgentID        string
	approvalIdentity       string
	approvalQueueDepth     int
	approvalSelectedAction int  // 0=allow once, 1=always allow, 2=deny
	approvalNoPersist      bool // request decides this call only; no session grant
	// approvalDeniedPaths lists the outside paths a path approval covers, capped
	// at the collector's limit; approvalDeniedPathCount is how many it touches.
	approvalDeniedPaths     []string
	approvalDeniedPathCount int
}

type toolCallGroupSegment struct {
	tool    string
	mixed   bool
	entries []*toolCallSegment
}

// delegationGroupSegment holds consecutive specialist delegations rendered in one
// bordered box. Never holds an advisor delegation. Entries are append-only and
// never reordered, so an entry pointer stays valid for the segment's lifetime.
type delegationGroupSegment struct {
	entries []*delegationDisplayState
	// box and settled are render-mutated caches, written during render rather
	// than by event handling.
	box     groupBoxCache
	settled settledGroupRows
}

type approvalPillData struct {
	tool        string
	mode        string
	preview     string
	kind        string // "path" or "mcp"
	server      string // MCP server name (empty for path)
	mcpToolName string // MCP tool name (empty for path)
	agentID     string
	identity    string
	queueDepth  int
	// selectedAction mirrors the tray selection for this request: 0=allow
	// once, 1=always allow, 2=deny.
	selectedAction int
	// noPersist marks a request decided for this call only; it offers no
	// session-wide grant.
	noPersist bool
	// deniedPaths lists the outside paths a path approval covers, capped at the
	// collector's limit; deniedPathCount is how many distinct paths it touches.
	deniedPaths     []string
	deniedPathCount int
	// cleared marks a pending pill dropped by terminal cleanup. It renders
	// nothing, unlike a resolved pill which reports its outcome.
	cleared  bool
	resolved bool
	accepted bool
}

type compactionBannerData struct {
	label    string
	subtitle string
	finished bool
	skipped  bool // finished without a compaction; renders no success mark
	summary  string

	// timing — set on first "compacting" event; computed on finish
	startTime int64  // unix nano; 0 when replaying history (no wall-clock available)
	elapsed   string // formatted elapsed time, set when finished

	// spinner state (updated by tick)
	spinnerFrame int

	// session context
	compactionCount int // running count of compactions in this session

	// compaction model (populated by the fallback selection; empty when unknown)
	compactionModel      string // canonical provider/model that ran the summary
	compactionModelAlias string // configured alias for compactionModel; empty when the reference is raw
	fallbackStatus       string // output.CompactionFallbackUsed or ...Skipped; empty when no fallback was involved
	fallbackReason       string // why the fallback was used or skipped

	// expanded toggles the detail rows below the one-row header (click the banner to toggle).
	expanded bool

	// compaction statistics (populated on finish)
	summarizedMessages       int
	retainedMessages         int
	retainedUnits            int
	retainedUserMessages     int
	retainedSubAgentResults  int
	requestBlock             string  // output.RequestBlock* status of the verbatim latest request
	requestBlockBytes        int     // size of the verbatim latest request
	mode                     string  // compaction mode reported by the engine
	beforeTokens             int     // prompt tokens before compaction
	beforePct                float64 // context usage % before compaction
	afterTokens              int     // prompt tokens after compaction
	afterPct                 float64 // context usage % after compaction
	summaryTitle             string  // human-readable summary title
	summaryBytes             int     // size of the generated summary
	summaryTokenBudget       int     // token budget for the summary call
	contextWindow            int     // model context window
	thresholdTokens          int     // token count that triggers compaction
	compactionThreshold      float64 // compaction trigger as a percentage of the context window
	thresholdAchieved        bool    // whether compaction brought usage under the threshold
	truncated                bool    // whether the prompt was truncated
	cacheReadTokens          int
	inputTokens              int
	cacheCreateTokens        int
	cacheReportedInputTokens int
}

type separatorData struct {
	label   string
	closing bool
	phase   bool
}

type delegationTranscriptEntryKind int

const (
	delegationTranscriptEntryAssistant delegationTranscriptEntryKind = iota
	delegationTranscriptEntryThinking
	delegationTranscriptEntryTool
)

type delegationTranscriptEntry struct {
	kind     delegationTranscriptEntryKind
	body     string
	source   output.ChunkSource
	tool     string
	args     string
	callID   string
	status   string
	hasError bool
}

// delegationLocator identifies one delegation: the segment that renders it and
// the state it renders. The segment may hold a single delegation or be a group,
// so a segment index alone no longer identifies a delegation.
type delegationLocator struct {
	seg int
	dd  *delegationDisplayState
}

// toolCallLocator identifies one regular tool call and its owning segment. The
// segment may hold a single call or a group.
type toolCallLocator struct {
	seg int
	td  *toolCallSegment
}

// delegationDisplayState tracks in-flight or finished delegation state for rendering.
type delegationDisplayState struct {
	isAdvisor bool
	agentID   string
	agentType string
	toolLabel string // specialized tool name used for rendering (e.g. "explore")
	// (see effectiveTypeLabel in content_render_delegation.go for how these two combine)
	taskPreview             string // truncated to ~80 chars
	promptText              string
	promptCollapsed         bool
	promptPreviewSrc        string
	promptPreview           string
	parentCallID            string
	parentArgs              string
	admission               *output.DelegationAdmission // nil until the occurrence is accepted
	startTime               int64                       // unix nano, set on DelegationStarted
	cacheWaiting            bool
	queuedForSlot           bool
	cacheWaitDeadline       int64  // unix nano, valid only when cacheWaiting
	elapsed                 string // formatted elapsed, set on Complete/Failed
	spinnerFrame            int    // index into spinnerFrames
	status                  string // "active" | "complete" | "failed"
	finalizedByCancellation bool   // true when cancellation finalized this display
	// result fields (Complete)
	resultStatus       string
	turnCount          int
	tokenCount         int
	toolCallCount      int
	cacheHitRate       float64
	cacheHitOK         bool
	latestCacheHitRate float64
	latestCacheHitOK   bool
	cacheReadTokens    int
	inputTokens        int
	cacheCreateTokens  int
	// cacheReportedInputTokens holds the prompt-side input total of the calls
	// whose provider reported cache data; zero means none did.
	cacheReportedInputTokens int
	modelName                string
	reasoning                string
	promptTokens             int
	contextWindow            int
	contextFillPct           float64 // last known context window occupancy %, 0 if unknown
	compactionCount          int     // cumulative child compactions this run; sub-agent boxes only
	outputTPS                float64 // latest per-turn output tokens/sec, 0 if unknown
	// failure field
	errMsg        string
	failureReason string // raw failure text from DelegationFailed; feeds the delivery row only, never rendered in the box
	// output text and visibility
	output    string
	collapsed bool
	// child transcript state
	currentOperation string
	entries          []delegationTranscriptEntry
	childToolEntries map[string]int
	// streamedAssistantText accumulates assistant chunk text for the current
	// assistant turn. It is reset when the turn's finalized message arrives, and
	// deliberately excludes thinking chunks so interleaved reasoning cannot hide
	// the streamed answer from the duplicate-final suppression check.
	streamedAssistantText string
	// follow_up state: set when this is a follow-up call to an existing child
	isFollowUp      bool
	followUpAgentID string   // the child agent being followed up on
	followUpFrom    []string // context_from IDs shown in the expanded prompt body
	// follow-up baseline: cumulative stats from the original child at the time
	// the follow_up tool was called. Used to compute per-follow-up deltas from
	// cumulative DelegationCompleteEvent payload values.
	baselineTurnCount     int
	baselineToolCallCount int
	advisorUse            int
	advisorMaxUses        int
	advisorBudget         int
	advisorUses           int
	advisorDenied         int
	advisorQuestion       string
	advisorFiles          []string
	// pendingInvestigations holds the display labels of the investigation
	// sub-agents that refused an advisor call; set only on that warning card.
	pendingInvestigations []string
	briefObjective        string
	briefContext          string
	briefDeliverable      string
	briefConstraints      []string
	briefSuccessCriteria  []string
	briefChecks           []string
	briefContextFrom      []string
}

type imagesAttachedRowData struct {
	id     string
	width  int
	height int
	size   string
	path   string
}

type imagesAttachedData struct {
	rows []imagesAttachedRowData
}

type contentSegment struct {
	kind               contentSegmentKind
	text               string
	timestamp          time.Time
	thinkData          *thinkingBlockData      // non-nil only for segmentThinkingBlock
	toolData           *toolCallSegment        // non-nil only for segmentToolCall
	toolGroupData      *toolCallGroupSegment   // non-nil only for segmentToolCallGroup
	approvalData       *approvalPillData       // non-nil only for segmentApprovalPill
	compactionData     *compactionBannerData   // non-nil only for segmentCompactionBanner
	separatorData      *separatorData          // non-nil only for segmentSeparator
	delegData          *delegationDisplayState // non-nil only for segmentDelegation
	delegGroupData     *delegationGroupSegment // non-nil only for segmentDelegationGroup
	imagesAttachedData *imagesAttachedData     // non-nil only for segmentImagesAttached
	deliveredData      *deliveredRows          // non-nil only for segmentSubAgentsFinished
	strandedData       *strandedResultsData    // non-nil only for segmentStrandedResults
	notesData          *releaseNotesData       // non-nil only for segmentReleaseNotes
	noticeSeverity     noticeSeverity          // segmentNotice only
	noticeCount        int                     // segmentNotice only: occurrences collapsed into this row
	noticeScope        string                  // segmentNotice only: agent ID rendered before the text; notices in different scopes never collapse
	noticeKey          string                  // segmentNotice only: full untruncated text, compared on collapse
	// streamAttempt identifies the root model call attempt that streamed this
	// segment. Zero means the segment was not created by the model stream, so a
	// retry reset never discards it.
	streamAttempt uint64
	// render cache at the active width, plus other recent widths (renderAtWidth).
	// Render-mutated: written during render, never by event handling.
	cachedRender      string
	cachedRenderWidth int
	cachedStamp       renderStamp
	altRenders        widthRenders
	// renderDirty is set by event handling and by processSegment itself (active
	// delegation and compaction forcing). Rendering or skipping a segment clears it.
	renderDirty bool
	// renderGen increments each time processSegment re-renders this segment.
	// Anchors record it at capture time so a same-width remap can skip the
	// matchRow scan while the render is unchanged.
	renderGen int
}

// spinnerFrames is the braille spinner sequence used for active delegations.
var spinnerFrames = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

type contentBuffer struct {
	structureGen      uint64
	segments          []contentSegment
	streaming         bool
	hadChunks         bool
	streamBuffer      string
	pendingAttempt    uint64 // attempt that wrote the pending stream text; 0 = no root attempt
	streamPreview     streamPreviewCache
	glamour           glamourPool
	styles            *theme.Styles
	modelBadge        func(backend string) (alias, effort string)
	modelAliasBadge   func(alias string) (name, effort string)
	glamourStyleSheet glamour.TermRendererOption
	glamourStyleKey   string
	previewStyleCache map[chroma.TokenType]lipgloss.Style
	collapseState     map[int]bool    // segment index → collapsed (for tool calls and thinking)
	segmentHeights    []int           // rendered line count per segment (recomputed in String())
	showThinking      bool            // from prefs; when false skip thinking segments
	lastShowThinking  bool            // last showThinking value observed by checkBufferDirty
	compaction        compactionState // when true skip thinking chunks from compaction
	streamAttempt     uint64          // root model call attempt; one identity per model call
	modelCallActive   bool            // a root model call is open and may be discarded
	streamingPhase    string          // "thinking" | "tool" | "answer" | ""
	streamingSource   output.ChunkSource
	tickCount         int   // incremented by 500ms tick, used for cursor blink
	lastRenderErr     error // captures the last render error for logging
	// delegation tracking
	lastDelegationEvent     map[string]int64                    // agentID → unix nano of the last event seen (stall display)
	asyncMode               bool                                // set once a ConversationState event is seen; parent cancels no longer finalise delegations
	activeDelegations       map[string]delegationLocator        // agentID → delegation locator (for in-flight delegations)
	activeToolCalls         map[string]toolCallLocator          // callID → regular tool-call locator
	openDelegations         map[string]delegationLocator        // parent callID → card started but not yet admitted
	delegations             map[occurrenceKey]delegationLocator // occurrence → card
	pendingDelegationStarts []delegationLocator                 // cards created by lifecycle events awaiting their parent tool call
	queuedDelegations       map[string]delegationLocator        // parentCallID → delegation box announced as queued, awaiting ToolCallStarted
	jumpFlash               jumpFlashState                      // delegation card whose header currently flashes after a jump
	activeAdvisorSegment    int                                 // 1-based segment index; 0 means none active
	skillNames              []string                            // skill names for command prefix matching
	mcpToolOrigins          map[string]MCPToolOrigin            // registry tool name -> MCP server/tool it came from
	maxDelegationBodyLines  int                                 // max lines for delegation body (transcript + prompt); 0 = uncapped
	releaseNotesMaxLines    int                                 // max transcript rows for a release-notes card, separator included; 0 = uncapped
	workingDir              string                              // current working directory for resolving relative paths
	homeDir                 string                              // home directory for resolving ~ paths

	// clock is the buffer's time source. Nil falls back to the package clock;
	// tests set it to pin time per instance.
	clock func() time.Time

	// Render cache. renderEpoch is bumped when MCP tool origins, a render input
	// shared by all segments, change, so inactive-width renders are not reused.
	// stringCacheWidth and stringCacheBlocks are written during render. Event
	// paths may clear them on structural changes.
	renderEpoch       int
	stringCacheWidth  int
	stringCacheBlocks []string

	// gen is bumped whenever an existing segment is mutated in place (never on
	// append). It invalidates the settled-prefix cache below so a retroactive
	// mutation of an already-settled segment cannot serve stale output.
	gen int

	// approvalHead is the coordinator's current FIFO head identity, refreshed
	// from the model before each event append. Queue depth suffixes attach to
	// this request, not to transcript order, because child pills and embedded
	// parent approvals may be appended out of coordinator order.
	approvalHead string

	// approvalCoordinated reports whether a coordinator drives the approval
	// queue. With one, an empty approvalHead means no request is left to prompt
	// and no depth suffix is attached; without one, depth falls back to the first
	// pending segment.
	approvalCoordinated bool

	// Settled-prefix cache: the joined render of segments [0, prefixCacheLen),
	// reused across dirty frames so streaming only re-walks the changing tail
	// (preview, spinners, live segments). Keyed on gen (retroactive mutation),
	// width (rendered segments depend on it), and showThinking (visibility).
	// Render-mutated: written during render. Event paths may clear them on
	// structural changes.
	prefixCacheSet          bool
	prefixCacheRendered     string
	prefixCacheLastKind     contentSegmentKind
	prefixCacheLen          int
	prefixCacheWidth        int
	prefixCacheShowThinking bool
	prefixCacheGen          int
}

func (b *contentBuffer) resolveDelegationModel(model string) (name, effort string) {
	model = strings.TrimSpace(model)
	if b.modelBadge != nil {
		return b.modelBadge(model)
	}
	return model, ""
}

// resolveAliasBadge resolves a badge from a delegation's already-known model
// alias, bypassing the ambiguous backend ID to alias reverse map.
func (b *contentBuffer) resolveAliasBadge(alias string) (string, string) {
	if b.modelAliasBadge != nil {
		return b.modelAliasBadge(alias)
	}
	return alias, ""
}

type contentEventHandler func(*contentBuffer, output.Event)

var contentEventHandlers = map[string]contentEventHandler{
	output.EventTypeThinkingChunk:                (*contentBuffer).appendThinkingChunkEvent,
	output.EventTypeAssistantChunk:               (*contentBuffer).appendAssistantChunkEvent,
	output.EventTypeApprovalRequested:            (*contentBuffer).appendApprovalRequestedEvent,
	output.EventTypeApprovalAccepted:             (*contentBuffer).appendApprovalDecisionEvent,
	output.EventTypeApprovalDenied:               (*contentBuffer).appendApprovalDecisionEvent,
	output.EventTypeDelegationAccepted:           (*contentBuffer).appendDelegationAcceptedEvent,
	output.EventTypeDelegationStarted:            (*contentBuffer).appendDelegationEvent,
	output.EventTypeDelegationComplete:           (*contentBuffer).appendDelegationEvent,
	output.EventTypeDelegationQueued:             (*contentBuffer).appendDelegationEvent,
	output.EventTypeDelegationCacheWaiting:       (*contentBuffer).appendDelegationEvent,
	output.EventTypeDelegationFailed:             (*contentBuffer).appendDelegationEvent,
	output.EventTypeSubAgentsDelivered:           (*contentBuffer).appendSubAgentsDeliveredEvent,
	output.EventTypeSubAgentResultsUnanswered:    (*contentBuffer).appendSubAgentResultsUnansweredEvent,
	output.EventTypeAdvisorStarted:               (*contentBuffer).appendAdvisorEvent,
	output.EventTypeAdvisorComplete:              (*contentBuffer).appendAdvisorEvent,
	output.EventTypeAdvisorBudgetExhausted:       (*contentBuffer).appendAdvisorEvent,
	output.EventTypeAdvisorPendingInvestigations: (*contentBuffer).appendAdvisorEvent,
	output.EventTypeProviderDiagnostic:           (*contentBuffer).appendProviderDiagnosticEvent,
	output.EventTypeToolCallStarted:              (*contentBuffer).appendToolCallStartedEvent,
	output.EventTypeToolCallQueued:               (*contentBuffer).appendToolCallQueuedEvent,
	output.EventTypeToolCallFinished:             (*contentBuffer).appendToolCallFinishedEvent,
	output.EventTypeStopReason:                   (*contentBuffer).appendStopReasonEvent,
	output.EventTypeAssistantMessage:             (*contentBuffer).appendAssistantMessageEvent,
	output.EventTypeContextReport:                (*contentBuffer).appendContextReportEvent,
	output.EventTypeModelCallStarted:             (*contentBuffer).appendModelCallStartedEvent,
	output.EventTypeModelCallFinished:            (*contentBuffer).appendModelCallDiagnosticsEvent,
	output.EventTypeContextDiagnostics:           (*contentBuffer).appendModelCallDiagnosticsEvent,
	output.EventTypeUserInput:                    (*contentBuffer).appendUserInputEvent,
	output.EventTypePhaseTransition:              (*contentBuffer).appendPhaseTransitionEvent,
	output.EventTypeRunStarted:                   func(*contentBuffer, output.Event) {},
	output.EventTypeRunFinished:                  func(*contentBuffer, output.Event) {},
	// ModeChanged transcript lines are appended explicitly by model_events.go
	// so the "mode → x" wording matches other status-line conventions.
	output.EventTypeModeChanged: func(*contentBuffer, output.Event) {},
	// OrchestrationLevelChanged transcript lines are appended elsewhere; this
	// registers the event type so it doesn't fall through as unhandled.
	output.EventTypeOrchestrationLevelChanged: func(*contentBuffer, output.Event) {},
	// ConfigWarning transcript lines are appended explicitly by model_events.go
	// (warning styling) so the event never mutates sandbox state.
	output.EventTypeConfigWarning: func(*contentBuffer, output.Event) {},
	// SkillTruncated transcript lines are appended explicitly by model_events.go
	// (warning styling); the event carries no transcript state of its own.
	output.EventTypeSkillTruncated: func(*contentBuffer, output.Event) {},
	// SkillState transcript lines are appended explicitly by model_events.go; the
	// event carries no transcript state of its own.
	output.EventTypeSkillState:  func(*contentBuffer, output.Event) {},
	output.EventTypeAPIRequest:  func(*contentBuffer, output.Event) {},
	output.EventTypeAPIResponse: (*contentBuffer).appendAPIResponseEvent,
	// SteerReceived is handled by model_events.go (AppendUser); no content
	// line is emitted here.
	output.EventTypeSteerReceived: func(*contentBuffer, output.Event) {},
	// MCPStatus is display-only state handled by model_events.go; no transcript
	// line is emitted here.
	output.EventTypeMCPStatus: func(*contentBuffer, output.Event) {},
	// ConversationReset clears the transcript from model_events.go, after this
	// no-op registration; the event carries no transcript line of its own.
	output.EventTypeConversationReset: func(*contentBuffer, output.Event) {},
	// Replay boundaries are display-only; replayed transcript lines come from
	// their own events.
	output.EventTypeReplayStarted:  func(*contentBuffer, output.Event) {},
	output.EventTypeReplayFinished: func(*contentBuffer, output.Event) {},
	// ConversationWarning notices are appended by model_events.go, which picks
	// the severity from the warning kind. No transcript line is emitted here.
	output.EventTypeConversationWarning: func(*contentBuffer, output.Event) {},
	// BashArtifactTruncated only reaches the Alt+E dev log. The artifact
	// status already tells the model that the saved output is partial.
	output.EventTypeBashArtifactTruncated: func(*contentBuffer, output.Event) {},
	// DelegationCacheReleased clears the card's cache-warm-up state without
	// producing a transcript line; the delegation card owns that state.
	output.EventTypeDelegationCacheReleased: (*contentBuffer).appendDelegationEvent,
}

func (b *contentBuffer) AppendEvent(event output.Event) {
	if event.Scope.AgentID != "" && b.appendScopedDelegationEvent(event) {
		return
	}
	// Redirect thinking chunks to active advisor segment if present and sourced from advisor.
	if event.Type == output.EventTypeThinkingChunk &&
		b.activeAdvisorSegment > 0 &&
		thinkingChunkSource(event) == output.ChunkSourceAdvisor {
		b.appendAdvisorEvent(event)
		return
	}
	if handler, ok := contentEventHandlers[event.Type]; ok {
		handler(b, event)
		return
	}
	// Drop scoped child transcript events that are not bound to any delegation.
	// Delegation lifecycle events (Started, Complete, Failed, etc.) are not in
	// this set and fall through to the top-level fallback path to reach
	// appendDelegationEvent via contentEventHandlers, which is correct.
	if event.Scope.AgentID != "" && isScopedChildTranscriptEvent(event.Type) {
		return
	}
	b.finishStreaming()
	line := strings.TrimSpace(output.FormatEvent(event))
	if shouldSuppressLine(line) {
		return
	}
	b.appendLine(line)
}

func thinkingChunkSource(event output.Event) output.ChunkSource {
	if payload, ok := event.Payload.(output.ThinkingChunkEvent); ok {
		return payload.Source
	}
	return ""
}

// AppendCompactionResult appends a centered separator line with the given label
// followed by the summary text rendered as a markdown block, then a closing separator.
func (b *contentBuffer) AppendCompactionResult(label string, summaryText string) {
	b.appendLabeledBlock(label, summaryText)
}

// appendLabeledBlock appends opening separator, markdown body, and closing separator.
func (b *contentBuffer) appendLabeledBlock(label string, body string) {
	b.segments = append(b.segments, contentSegment{
		kind:          segmentSeparator,
		separatorData: &separatorData{label: label},
		renderDirty:   true,
	})
	b.appendMarkdownBlock(body)
	b.segments = append(b.segments, contentSegment{
		kind:          segmentSeparator,
		separatorData: &separatorData{label: label, closing: true},
		renderDirty:   true,
	})
}

func (b *contentBuffer) appendPhaseTransitionEvent(event output.Event) {
	b.finishStreaming()
	b.appendStyled(strings.TrimSpace(output.FormatEvent(event)), segmentStatus)
}

// AppendPhaseDivider appends a phase transition divider to mark the beginning of a new oneshot phase.
func (b *contentBuffer) AppendPhaseDivider(phaseName string) {
	b.segments = append(b.segments, contentSegment{
		kind:          segmentSeparator,
		separatorData: &separatorData{label: "Phase: " + phaseName, phase: true},
		renderDirty:   true,
	})
}
