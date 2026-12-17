package tui

import (
	"context"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/filesearch"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/tui/theme"
	"github.com/luispabon/steiner/internal/update"
	"github.com/luispabon/steiner/internal/usagestats"
)

// SessionLister is the interface for querying and loading sessions.
type SessionLister interface {
	List() ([]session.IndexEntry, error)
	Load(id string) (session.Session, error)
}

// steerQueue is the pending steering-message queue the composer enqueues
// into, the queued-message box renders from, and ctrl+g takes back from.
// *agent.SteerQueue satisfies it.
type steerQueue interface {
	Add(agent.SteerMessage)
	Drain() []agent.SteerMessage
	Snapshot() []agent.SteerMessage
	Len() int
}

type approvalState struct {
	active bool
	tool   string
	approvalRequest
	selectedAction int
}

type workflowHandoffLaunch struct {
	interactive.WorkflowHandoffLaunch
	waiting bool
	// cancelled marks a settlement cancelled while in flight. Its outcome still
	// reconciles the UI and presents a launch that ran, but never restores a draft.
	cancelled bool
	cancel    context.CancelFunc
}

type tickMsg struct{}

// sessionTickMsg carries the generation of the session timer chain that sent
// it, so a tick from a chain the session has since replaced is ignored.
type sessionTickMsg struct{ gen int }

type composerBlinkMsg struct{}

type setAccentMsg struct{ preset string }

type toggleThinkingMsg struct{}

const (
	exitFlowPhaseNone = iota
	exitFlowPhaseCounting
	exitFlowPhaseCleanup
)

const (
	inputRailWidth = 1
	inputPadX      = 1
	inputPadY      = 1
	inputTailFill  = 1
)

// Model owns the interactive TUI state and rendering pipeline.
type Model struct {
	width    int
	height   int
	viewport scrollModel
	frame    *frameStats
	input    textarea.Model
	content  contentBuffer
	status   statusState
	sidebar  sidebarState
	git      *gitState

	approval      approvalState
	activity      activityState
	external      <-chan tea.Msg
	autoScroll    bool
	contentTopPad int
	pin           viewPin
	devLog        devLogState
	devLogOverlay devLogOverlay

	// sub-agent jump state (delegation_jump.go)
	jumpTarget          occurrenceKey // last jump target; zero value = none
	jumpAt              time.Time     // when jumpTarget was set; gates the alt+/ expand window
	jumpFlashEpoch      int           // bumped on every jump; stale flash ticks are ignored
	jumpFlashLeft       int           // remaining half-phases of the active flash
	skillNames          []string
	skillDescriptions   map[string]string
	mcpEnabled          bool
	lspEnabled          bool
	subAgentsEnabled    bool
	orchestrationLevel  config.OrchestrationLevel
	mcpServers          []MCPServerStatus
	lspServers          []LSPServerStatus
	mcpToolOrigins      map[string]MCPToolOrigin
	mcpWarned           map[string]bool // servers that already surfaced a failure warning in the current failure generation
	enabledSkills       map[string]bool
	modelNames          []string
	modelEntries        []ModelEntry
	modelEntriesUpdates <-chan []ModelEntry
	modelBackendAlias   map[string]string
	modelContexts       map[string]int
	modelBaseURLs       map[string]string
	modelProviderNames  map[string]string
	controller          interactive.Controller
	recorder            *usagestats.Recorder
	activeTheme         theme.Theme
	palette             theme.Palette
	// styles is shared by pointer across Model and every sub-component that
	// embeds a styles field; theme.Styles must be treated as immutable after
	// construction, and the accent-change path must allocate a fresh Styles
	// rather than mutating this one in place.
	styles                       *theme.Styles
	historyDraft                 string
	historyDraftMarkers          []imageMarker
	fileHistory                  []string
	fileHistoryIdx               int
	completionCandidates         []string
	completionIdx                int
	helpVisible                  bool
	showThinking                 bool
	compaction                   compactionState
	accentPreset                 string
	sidebarPosition              string
	slashOverlay                 slashOverlay
	fileList                     fileListOverlay
	mcpOverlay                   mcpOverlay
	lspOverlay                   lspOverlay
	filePicker                   filePickerOverlay
	fileIndex                    *filesearch.Index
	fileSearcher                 *fileSearcher
	fileSearchCancel             context.CancelFunc
	fileSearchSeq                uint64
	filePickerMRU                []string
	sessionPicker                sessionPickerOverlay
	subAgentPicker               subAgentPickerOverlay
	oneshotResumePicker          oneshotResumePickerOverlay
	modelPicker                  modelPickerOverlay
	modelReasoningCapabilities   map[string]provider.ReasoningCapabilities
	modelReasoningEfforts        map[string]string
	currentModelAlias            string
	reasoningPicker              reasoningPickerOverlay
	reasoningLabels              map[string]string
	resolveReasoningFunc         func() (map[string]provider.ReasoningCapabilities, map[string]string)
	checkUpdateFunc              func() (string, bool)
	pollLSPStatesFunc            func() []LSPServerStatus
	worktreePlan                 *WorktreeCleanupPlan
	exitFlowPhase                int
	exitCountCancel              context.CancelFunc
	worktreeCleanupModal         confirmModalState
	resolveReasoningForAliasFunc func(alias string) (provider.ReasoningCapabilities, string)
	reasoningBatchResolved       bool
	planPicker                   planPickerOverlay
	accentPicker                 accentPickerOverlay
	profilePicker                profilePickerOverlay
	orchestrationPicker          orchestrationPickerOverlay
	orchestrationConfirm         confirmModalState
	pendingOrchestrationLevel    config.OrchestrationLevel
	modelSwitchConfirm           confirmModalState
	pendingModelName             string
	pendingModelReasoning        *provider.ReasoningOverride
	pickerFromKeybind            bool // the open model or profile picker came from alt+m/alt+p; Enter and Esc leave the composer alone
	contextOverlay               contextOverlayState
	usageOverlay                 usageOverlayState
	exitModal                    confirmModalState
	workflowHandoff              workflowHandoffModalState
	delegateCancelModal          delegateCancelModalState
	sessionStore                 SessionLister
	interruptPending             bool
	// stopErrorShown is set by a stop reason that carries an error. The next
	// conversation run warning is then suppressed as a duplicate.
	stopErrorShown               bool
	convState                    output.ConversationStateEvent
	convStateSeen                bool
	convLabelShown               bool
	strandedResults              int // sub-agent results delivered but never answered; drives the activity-row warning
	suppressWorkflowHandoffRun   bool
	pendingWorkflowHandoffLaunch *workflowHandoffLaunch
	contentDirty                 bool
	syncDebounceSeq              int
	reflow                       resizeReflow
	mousePressX                  int
	mousePressY                  int
	pressDragged                 bool
	lastToggle                   toggleMemo
	sidebarPressX, sidebarPressY int  // sidebar press cell awaiting release; -1 when none
	overlayPress                 bool // press inside the context overlay owns the next release
	selection                    selectionState
	lastClickTime                time.Time
	lastClickPos                 selectionPoint
	clickCount                   int
	activeRegion                 selectionRegion
	screenLines                  []string
	screenFrame                  string // last pre-highlight frame rendered during a drag; stripped into screenLines on demand
	screenFramePending           bool
	highlightCache               highlightCache
	highlightCacheStyles         *theme.Styles
	dragScrollDir                int // 0 none, -1 up, 1 down while drag-hovering a viewport edge
	dragScrollTicking            bool
	dragScrollEpoch              int
	dragLastX                    int
	dragLastY                    int
	lastWheelMouseAt             time.Time
	lastMouseMotionAt            time.Time // buttonless motion, seen only by filterMouseMotion
	pointer                      pointerPos
	rosterLayoutCache            rosterLayoutCache
	primaryModel                 string
	profileNames                 []string
	profilePreviews              map[string]interactive.ProfilePreview
	imageMarkers                 []imageMarker
	imageRecoveries              []imageRecoveryBatch
	imageDeliveryWarningAttempt  string
	localImageCounter            int
	oneshotRunning               bool
	oneshotPhase                 string
	steers                       steerQueue
	oneshotRunnerFactory         OneshotRunnerFactoryBuilder
	notifier                     notifier
	mode                         string // current execution mode: "plan" or "build"
	ticking                      bool
	imageStore                   *agent.ImageStore
	visionCapabilities           *agent.VisionCapabilities
	sessionResetCleanup          func()
	clearConversationHooks       func()
	// promptCacheColdAt is the last successful main request start plus the
	// provider's prompt cache TTL (RunRequest.PromptCacheTTL), independent of
	// any compaction fallback. Zero means untracked.
	promptCacheColdAt time.Time
	// sessionStartedAt is the wall clock time of the current session's first
	// prompt. The sidebar shows it as the start time.
	sessionStartedAt *time.Time
	// sessionRuntime is the active runtime accumulated so far, excluding idle
	// spans and spans parked on finished sub-agent results.
	sessionRuntime time.Duration
	// sessionActiveSince is when the current active runtime span began; nil
	// while the runtime is frozen.
	sessionActiveSince *time.Time
	// sessionTickGen invalidates session timer chains armed for a session the
	// user has since cleared, forked or replaced.
	sessionTickGen int
	// rootTurnActive is the root turn latch: set by a submit or a run start,
	// cleared by a run finish, a root stop reason or a non-generating driver
	// state. It starts the runtime at a prompt, covers a compaction run while the
	// driver is idle, and is the only source when no driver state is seen. The
	// driver's generating state stays authoritative while it is known.
	rootTurnActive                bool
	pendingVisionChangeDuringTurn bool
	ordinaryModelAlias            string
	// compactionRunActive latches a root compaction run from its active
	// diagnostic until the run finishes or is stopped. Compaction display state
	// is transient (a terminal diagnostic or a run start can clear it before the
	// run's finish event), so the runtime reads this latch instead.
	compactionRunActive bool

	// Render caches for width/height-dependent styles.
	hDividerCacheWidth      int
	hDividerCacheRendered   string
	scrollbarCacheKey       scrollbarCacheKey
	scrollbarCacheRendered  string
	scrollbarCellStyles     *theme.Styles
	scrollbarThumbCell      string
	scrollbarTrackCell      string
	padLineCacheWidth       int
	padLineCacheRendered    string
	fmtBgCacheWidth         int
	bgFormat                bgFormatCache
	vpViewCache             string
	overlayCache            overlayComposeCache
	helpCompose             overlayComposeCache
	overlayMemos            overlayRenderMemos
	vpViewCacheScrollY      int
	vpViewCacheWidth        int
	vpViewCacheHasScrollbar bool

	statusViewCacheSet      bool
	statusViewCacheKey      statusState
	statusViewCacheWidth    int
	statusViewCacheRendered string

	sidebarViewCacheSet      bool
	sidebarRenders           int // renderSidebar cache misses
	sidebarViewCacheKey      sidebarCacheKey
	sidebarViewCacheFiles    []gitModifiedFile
	sidebarViewCacheRoster   []rosterEntry
	roster                   subAgentRoster
	sidebarViewCacheRendered string

	activityViewCacheSet      bool
	activityViewCacheKey      activityCacheKey
	activityViewCacheRendered string

	inputViewCacheSet      bool
	inputViewCacheKey      inputViewCacheKey
	inputViewCacheSkills   []string
	inputViewCacheRendered string

	vDividerCacheStyles   *theme.Styles
	vDividerCacheHeight   int
	vDividerCacheRendered string

	composerBlinkOn  bool
	composerBlinking bool

	// workflowHandoffDeferredEvents holds runtime events received while the
	// shared handoff settlement command is in flight.
	workflowHandoffDeferredEvents []output.Event
	// flushingDeferredEvents is set while buffered events apply. Their interrupted-tail
	// check already ran on arrival, so a later interrupt cannot hide them.
	flushingDeferredEvents bool

	lastCursorLine int
	lastCursorCol  int

	version                   string
	fetchReleaseNotesFunc     func() (update.ReleaseNotes, error)
	autoReleaseNotes          bool
	hideReleaseNotes          bool
	releaseNotesFetching      bool
	releaseNotesInFlightAuto  bool
	releaseNotesPromoteManual bool
	releaseNotesSuppressed    bool
	// appendReleaseNotesFn overrides the transcript append; nil renders the
	// display-only card. Tests set it to observe the append without depending
	// on the card renderer.
	appendReleaseNotesFn func(update.ReleaseNotes, bool)
}
