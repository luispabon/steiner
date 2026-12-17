package tui

import (
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/toolpreview"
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

// approvalRequest is the request-scoped payload shared by the active tray
// state, embedded tool-call approvals, and standalone approval pills. It holds
// the approval request identity and display/authorization fields; the tool
// name, lifecycle state (pending, resolved, accepted), selection, and queue
// depth stay on the outer structs.
type approvalRequest struct {
	mode        string
	preview     string
	kind        string // "path" or "mcp"
	server      string // MCP server name (empty for path)
	mcpToolName string // MCP tool name (empty for path)
	identity    string
	// noPersist marks a request decided for this call only, such as a sandbox
	// retry. The tray drops the session-wide grant action and treats a submitted
	// one as allow once.
	noPersist bool
	// deniedPaths lists the outside paths a path approval covers, capped at the
	// collector's limit; deniedPathCount is how many distinct paths it touches.
	deniedPaths     []string
	deniedPathCount int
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
	toolPreview  toolpreview.Preview
	// approval state — embedded in the tool row instead of a sibling pill
	approvalPending  bool
	approvalResolved bool
	approvalAccepted bool
	approvalRequest
	approvalAgentID        string
	approvalQueueDepth     int
	approvalSelectedAction int // 0=allow once, 1=always allow, 2=deny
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
	tool string
	approvalRequest
	agentID    string
	queueDepth int
	// selectedAction mirrors the tray selection for this request: 0=allow
	// once, 1=always allow, 2=deny.
	selectedAction int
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
