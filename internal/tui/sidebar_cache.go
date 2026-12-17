package tui

import (
	"slices"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// sidebarStateComparable mirrors every field of sidebarState except
// modifiedFiles and lspServers, both slices that make sidebarState itself
// non-comparable. It exists solely so sidebar render caching can key on "the
// entire input" the way statusState's cache does (see renderStatus):
// comparing this projection plus a separate modifiedFiles comparison covers
// every field View reads, so the cache cannot go stale without the
// comparison catching it. lspServers needs no equivalent separate
// comparison: lspRow only reads the precomputed lsp* scalars below (see
// recomputeLSPAggregate), which are part of this projection, so a change to
// lspServers with no scalar change cannot occur. TestSidebarStateComparableFieldParity
// pins this struct's field set against sidebarState's so an added field
// cannot be silently missed.
type sidebarStateComparable struct {
	expanded               bool
	model                  string
	reasoning              string
	version                string
	updateAvailable        bool
	latestVersion          string
	profile                string
	provider               string
	providerName           string
	homeDir                string
	promptUsed             int
	budgetUsed             int
	contextBudget          int
	currentTurn            int
	maxTurns               int
	compaction             compactionState
	cacheMinutes           int
	cachePhase             promptCachePhase
	branch                 string
	dirty                  bool
	ahead                  int
	workingDir             string
	activeSkill            string
	styles                 *theme.Styles
	tickCount              int
	perfDurationMs         int64
	perfTTFTMs             int64
	perfOutputTPS          float64
	sessionCacheHitRate    float64
	sessionCacheHitRateOK  bool
	lastRequestCacheRate   float64
	lastRequestCacheRateOK bool
	lastRequestCompaction  bool
	startedLocal           string
	runtimeActive          bool
	runtimeElapsedSec      int64
	oneshotPhase           string
	sandboxStatus          string
	orchestrationLevel     string
	execMode               string
	mcpConnected           int
	mcpTotal               int
	mcpConnecting          bool
	mcpFailed              bool
	lspActive              int
	lspTotalKnown          int
	lspStarting            bool
	lspFailed              bool
	lspSingleName          string
	subAgentsNow           int64
	rosterHover            string
}

// comparable projects s onto its comparable fields (everything but
// modifiedFiles).
func (s sidebarState) comparable() sidebarStateComparable {
	tick, now := s.tickCount, s.subAgentsNow
	spinning, clocked := s.animation()
	if !spinning {
		tick = 0
	}
	if !clocked {
		now = 0
	}
	return sidebarStateComparable{
		expanded:               s.expanded,
		model:                  s.model,
		reasoning:              s.reasoning,
		version:                s.version,
		updateAvailable:        s.updateAvailable,
		latestVersion:          s.latestVersion,
		profile:                s.profile,
		provider:               s.provider,
		providerName:           s.providerName,
		homeDir:                s.homeDir,
		promptUsed:             s.promptUsed,
		budgetUsed:             s.budgetUsed,
		contextBudget:          s.contextBudget,
		currentTurn:            s.currentTurn,
		maxTurns:               s.maxTurns,
		compaction:             s.compaction,
		cacheMinutes:           s.cacheMinutes,
		cachePhase:             s.cachePhase,
		branch:                 s.branch,
		dirty:                  s.dirty,
		ahead:                  s.ahead,
		workingDir:             s.workingDir,
		activeSkill:            s.activeSkill,
		styles:                 s.styles,
		tickCount:              tick,
		perfDurationMs:         s.perfDurationMs,
		perfTTFTMs:             s.perfTTFTMs,
		perfOutputTPS:          s.perfOutputTPS,
		sessionCacheHitRate:    s.sessionCacheHitRate,
		sessionCacheHitRateOK:  s.sessionCacheHitRateOK,
		lastRequestCacheRate:   s.lastRequestCacheRate,
		lastRequestCacheRateOK: s.lastRequestCacheRateOK,
		lastRequestCompaction:  s.lastRequestCompaction,
		startedLocal:           s.startedLocal,
		runtimeActive:          s.runtimeActive,
		runtimeElapsedSec:      s.runtimeElapsedSec,
		oneshotPhase:           s.oneshotPhase,
		sandboxStatus:          s.sandboxStatus,
		orchestrationLevel:     s.orchestrationLevel,
		execMode:               s.execMode,
		mcpConnected:           s.mcpConnected,
		mcpTotal:               s.mcpTotal,
		mcpConnecting:          s.mcpConnecting,
		mcpFailed:              s.mcpFailed,
		lspActive:              s.lspActive,
		lspTotalKnown:          s.lspTotalKnown,
		lspStarting:            s.lspStarting,
		lspFailed:              s.lspFailed,
		lspSingleName:          s.lspSingleName,
		subAgentsNow:           now,
		rosterHover:            s.rosterHover,
	}
}

// animation reports what the sidebar currently displays that depends on the
// tick phase (spinner frames, the compaction blink) and on the live clock
// (elapsed time of roster rows with no finish time). The render cache keys on
// tickCount and subAgentsNow only while the matching flag is set, so ticks that
// change nothing visible do not invalidate it. Keep in sync with the readers of
// tickCount (mcpRow, lspRow, rosterRow, compactDotLine) and subAgentsNow
// (rosterRow).
func (s sidebarState) animation() (spinning, clocked bool) {
	spinning = s.mcpConnecting || s.lspStarting || s.compaction.Active()
	for _, e := range s.subAgents {
		if e.status == rosterRunning {
			spinning = true
		}
		if e.status != rosterQueued && e.finishTime == 0 {
			clocked = true
		}
	}
	return spinning, clocked
}

// sidebarCacheKey is the full render cache key for sidebarState.View: the
// comparable projection of every scalar field, plus the render dimensions
// (View's own parameters) and modifiedFiles (compared separately since a
// slice can't be part of a comparable struct).
type sidebarCacheKey struct {
	width, height int
	state         sidebarStateComparable
}

// renderSidebar memoizes sidebarState.View, keyed on every field View reads.
// Unlike the choke-point pattern used elsewhere in this package (bump a
// counter at known invalidation sites), this key is the input itself: any
// write to any sidebar field, from anywhere, changes the key and forces a
// fresh render. That matters here because sidebar fields are written directly
// from many sites across the package, including model_state.go,
// model_events*.go, model_init.go, model_reset.go, model_budget.go and
// subagent_roster.go, and most of them do not go through syncSidebar: a
// choke-point counter would have to be threaded through all of them to stay
// complete, and any site missed would serve a stale frame indefinitely. The
// comparable-projection key sidesteps that enumeration risk entirely.
func (m *Model) renderSidebar(width, height int) string {
	key := sidebarCacheKey{width: width, height: height, state: m.sidebar.comparable()}
	if m.sidebarViewCacheSet && m.sidebarViewCacheKey == key &&
		slices.Equal(m.sidebarViewCacheFiles, m.sidebar.modifiedFiles) &&
		slices.Equal(m.sidebarViewCacheRoster, m.sidebar.subAgents) {
		return m.sidebarViewCacheRendered
	}
	m.sidebarRenders++
	rendered := m.sidebar.View(width, height)
	m.sidebarViewCacheSet = true
	m.sidebarViewCacheKey = key
	m.sidebarViewCacheFiles = append([]gitModifiedFile(nil), m.sidebar.modifiedFiles...)
	m.sidebarViewCacheRoster = append([]rosterEntry(nil), m.sidebar.subAgents...)
	m.sidebarViewCacheRendered = rendered
	return rendered
}
