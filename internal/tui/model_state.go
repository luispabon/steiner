package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tui/theme"
	"github.com/luispabon/steiner/internal/usagestats"
)

func (m *Model) resolvedPalette() theme.Palette {
	if m.palette.SidebarBG != "" && m.palette.ContentBG != "" {
		return m.palette
	}
	if m.styles != nil && m.styles.Palette.SidebarBG != "" {
		return m.styles.Palette
	}
	return theme.DefaultPalette()
}

type scrollbarCacheKey struct {
	yOffset, height, totalLines int
}

// inputViewCacheKey is the full render cache key for renderInputView:
// every model field the input render path reads, plus the render
// dimensions and blink state. skillNames is compared separately because
// a slice cannot be part of a comparable struct. Package globals read by
// the path (slashCommands, imageMarkerPattern, commandsAcceptingArbitraryArgs)
// are assigned only at package init and never written at runtime, so
// they are deliberately absent from the key. Render now depends on blink
// phase, and composerBlinkMsg (not a timestamp) drives the invalidation edge.
type inputViewCacheKey struct {
	contentWidth   int
	height         int
	value          string
	cursorLine     int
	cursorColumn   int
	placeholder    string
	oneshotRunning bool
	styles         *theme.Styles
	cursorBlinkOn  bool
}

func (m *Model) applyModelSelection(modelName, providerBaseURL string) {
	m.primaryModel = strings.TrimSpace(modelName)
	m.currentModelAlias = m.primaryModel
	m.status.model = m.primaryModel
	m.status.reasoning = m.reasoningLabels[modelName]
	m.sidebar.model = modelName
	m.sidebar.provider = strings.TrimSpace(providerBaseURL)
	if name, ok := m.modelProviderNames[modelName]; ok {
		m.sidebar.providerName = name
	}
	m.sidebar.contextBudget = m.contextBudgetForModel(modelName)
	m.sidebar.reasoning = m.reasoningLabels[modelName]
	m.sidebar.promptUsed = 0
	m.sidebar.budgetUsed = 0
	m.status.contextMeasured = false
	if m.sidebar.contextBudget > 0 {
		m.status.context = fmt.Sprintf("ctx 0/%d", m.sidebar.contextBudget)
	} else {
		m.status.context = ""
	}
	m.syncSidebar()
}

// syncSidebar refreshes the sidebar from the model at the current wall clock.
func (m *Model) syncSidebar() {
	m.syncSidebarAt(time.Now())
}

// syncSidebarAt refreshes the sidebar from the model at now, so the session
// start label and the runtime both reflect the same instant. Tests pin now to
// cross a local midnight without overriding the package clock.
func (m *Model) syncSidebarAt(now time.Time) {
	m.sidebar.model = strings.TrimSpace(m.primaryModel)
	m.sidebar.provider = strings.TrimSpace(m.sidebar.provider)
	m.sidebar.providerName = strings.TrimSpace(m.sidebar.providerName)
	m.sidebar.activeSkill = m.activeSkillName()
	snap := m.git.Snapshot()
	m.sidebar.branch = snap.branch
	m.sidebar.dirty = snap.dirty
	m.sidebar.ahead = snap.ahead
	m.sidebar.modifiedFiles = snap.modifiedFiles
	m.sidebar.workingDir = strings.TrimSpace(m.sidebar.workingDir)
	if m.recorder != nil {
		sr := m.recorder.SessionReportFor(usagestats.SourceParent)
		rate, ok := sr.HitRate()
		m.sidebar.sessionCacheHitRate = rate
		m.sidebar.sessionCacheHitRateOK = ok
		lastRate, lastOK := sr.LastHitRate()
		m.sidebar.lastRequestCacheRate = lastRate
		m.sidebar.lastRequestCacheRateOK = lastOK
		m.sidebar.lastRequestCompaction = sr.LastCallKind == usagestats.CallKindCompaction
	}
	m.syncRoster()
	m.syncSessionClockAt(now)
	m.sidebar.runtimeActive = m.sessionStartedAt != nil
	m.sidebar.runtimeElapsedSec = 0
	m.sidebar.startedLocal = ""
	if m.sessionStartedAt != nil {
		m.sidebar.runtimeElapsedSec = int64(m.sessionRuntimeAt(now) / time.Second)
		m.sidebar.startedLocal = sessionStartDisplay(*m.sessionStartedAt, now)
	}
	m.sidebar.mcpConnected = 0
	m.sidebar.mcpTotal = 0
	m.sidebar.mcpConnecting = false
	m.sidebar.mcpFailed = false
	for _, server := range m.mcpServers {
		if server.State == "disabled" {
			continue
		}
		m.sidebar.mcpTotal++
		if server.State == "connected" {
			m.sidebar.mcpConnected++
		}
		if server.State == "connecting" || server.State == "reconnecting" {
			m.sidebar.mcpConnecting = true
		}
		if server.State == "failed" {
			m.sidebar.mcpFailed = true
		}
	}
	m.sidebar.lspServers = sortLSPServerStatuses(m.lspServers)
	m.sidebar.recomputeLSPAggregate()
}

func (m *Model) activeSkillName() string {
	if m == nil {
		return ""
	}
	for _, name := range m.skillNames {
		if m.enabledSkills[name] {
			return name
		}
	}
	return ""
}

// resolveReasoningForAliasIfPending synchronously resolves reasoning
// capabilities for a single model alias when nothing is yet known about that
// alias — i.e. it is absent from m.modelReasoningCapabilities. This covers
// both the startup window (before the async modelReasoningResolvedMsg
// arrives) and models the startup batch never covers at all, such as a
// discovered-but-unaliased model that isn't listed under cfg.Models.Definitions.
// Once an alias has an entry in m.modelReasoningCapabilities — whether from
// the batch or from a prior on-demand resolve — this is a no-op for that
// alias.
func (m *Model) resolveReasoningForAliasIfPending(alias string) *Model {
	if _, known := m.modelReasoningCapabilities[alias]; known || m.resolveReasoningForAliasFunc == nil {
		return m
	}
	caps, effort := m.resolveReasoningForAliasFunc(alias)
	if m.modelReasoningCapabilities == nil {
		m.modelReasoningCapabilities = make(map[string]provider.ReasoningCapabilities)
	}
	m.modelReasoningCapabilities[alias] = caps
	if m.modelReasoningEfforts == nil {
		m.modelReasoningEfforts = make(map[string]string)
	}
	m.modelReasoningEfforts[alias] = effort
	if label := reasoningSidebarLabel(effort, caps); label != "" {
		if m.reasoningLabels == nil {
			m.reasoningLabels = make(map[string]string)
		}
		m.reasoningLabels[alias] = label
	}
	return m
}
