package tui

import (
	"fmt"
	"math/rand"
	"os"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tui/theme"
)

// resolveAccentPreset resolves an accent preset name to its hex color value.
// If preset is "random", it returns a random preset from AccentPresets.
// Otherwise, it returns the hex value for the named preset, or "" if not found.
// randIntn is used for random selection and allows deterministic testing.
func resolveAccentPreset(preset string, randIntn func(int) int) string {
	if preset == "random" {
		// Collect all preset keys in sorted order for deterministic randomness
		keys := sortedKeys(theme.AccentPresets)

		if len(keys) == 0 {
			return ""
		}
		idx := randIntn(len(keys))
		return theme.AccentPresets[keys[idx]]
	}
	return theme.AccentPresets[preset]
}

func setEnabledSkills(enabled map[string]bool, names []string) {
	for name := range enabled {
		enabled[name] = false
	}
	for _, name := range names {
		if _, ok := enabled[name]; ok {
			enabled[name] = true
		}
	}
}

func (m *Model) setEnabledSkills(names []string) {
	if m.enabledSkills == nil {
		m.enabledSkills = make(map[string]bool, len(m.skillNames))
		for _, name := range m.skillNames {
			m.enabledSkills[name] = false
		}
	}
	setEnabledSkills(m.enabledSkills, names)
}

func newModel(cfg Config, external <-chan tea.Msg) *Model {
	input := newModelInput()
	enabledSkills := make(map[string]bool, len(cfg.SkillNames))
	for _, name := range cfg.SkillNames {
		enabledSkills[name] = false
	}
	setEnabledSkills(enabledSkills, cfg.InitialEnabledSkills)

	accentHex := resolveAccentPreset(cfg.AccentPreset, rand.Intn)
	if accentHex == "" {
		accentHex = theme.AccentPresets["amber"]
	}
	palette, err := theme.ResolvePalette(cfg.SidebarBG, cfg.ContentBG)
	if err != nil {
		palette = theme.DefaultPalette()
	}
	s := theme.BuildStyles(accentHex, palette)

	m := Model{
		palette:  palette,
		width:    80,
		height:   24,
		viewport: newScrollModel(80, 22),
		input:    input,
		sidebar:  newSidebarState(),
		git:      newGitState(cfg.WorkingDir),

		external:                     external,
		autoScroll:                   true,
		skillNames:                   append([]string(nil), cfg.SkillNames...),
		skillDescriptions:            cloneStringMap(cfg.SkillDescriptions),
		enabledSkills:                enabledSkills,
		mcpEnabled:                   cfg.MCPEnabled,
		lspEnabled:                   cfg.LSPEnabled,
		mcpServers:                   cfg.MCPServers,
		mcpToolOrigins:               cfg.MCPToolOrigins,
		modelNames:                   append([]string(nil), cfg.ModelNames...),
		modelEntries:                 cloneModelEntries(cfg.Entries),
		modelEntriesUpdates:          cfg.ModelEntriesUpdates,
		modelBackendAlias:            cloneStringMap(cfg.ModelBackendAlias),
		modelContexts:                cloneModelContexts(cfg.ModelContexts),
		modelBaseURLs:                cloneStringMap(cfg.ModelBaseURLs),
		modelProviderNames:           cloneStringMap(cfg.ModelProviderNames),
		modelReasoningCapabilities:   cloneModelReasoningCapabilities(cfg.ModelReasoningCapabilities),
		modelReasoningEfforts:        cloneStringMap(cfg.ModelReasoningEfforts),
		reasoningLabels:              newReasoningLabels(cfg.ModelReasoningEfforts, cfg.ModelReasoningCapabilities),
		controller:                   cfg.Controller,
		steers:                       cfg.SteerQueue,
		recorder:                     cfg.Recorder,
		activeTheme:                  resolveTheme(cfg.Theme),
		styles:                       &s,
		historyDraft:                 "",
		fileHistory:                  []string{},
		fileHistoryIdx:               -1,
		showThinking:                 cfg.ShowThinking,
		accentPreset:                 cfg.AccentPreset,
		sidebarPosition:              cfg.SidebarPosition,
		mousePressX:                  -1,
		mousePressY:                  -1,
		sidebarPressX:                -1,
		sidebarPressY:                -1,
		oneshotRunnerFactory:         cfg.OneshotRunnerFactory,
		imageStore:                   cfg.ImageStore,
		visionCapabilities:           cfg.VisionCapabilities,
		sessionResetCleanup:          cfg.SessionResetCleanup,
		clearConversationHooks:       cfg.ClearConversationHooks,
		worktreePlan:                 cfg.WorktreeCleanup,
		resolveReasoningFunc:         cfg.ResolveReasoningFunc,
		resolveReasoningForAliasFunc: cfg.ResolveReasoningForAliasFunc,
		checkUpdateFunc:              cfg.CheckUpdateFunc,
		version:                      cfg.Version,
		fetchReleaseNotesFunc:        cfg.FetchReleaseNotesFunc,
		autoReleaseNotes:             cfg.AutoReleaseNotes,
		hideReleaseNotes:             cfg.HideReleaseNotes,
		pollLSPStatesFunc:            cfg.PollLSPStatesFunc,
		mode:                         cfg.InitialMode,
		ticking:                      true,
	}

	m.reasoningBatchResolved = cfg.ResolveReasoningFunc == nil
	m.notifier = cfg.Notifier
	m.configureModelState(cfg, accentHex)
	return &m
}

func newModelInput() textarea.Model {
	input := textarea.New()
	input.Prompt = ""
	input.Placeholder = "ask steiner — / for commands, @ for files"
	input.ShowLineNumbers = false
	input.CharLimit = 0
	input.MaxWidth = 0
	input.SetHeight(1)
	input.MaxHeight = 30
	input.KeyMap.CharacterBackward = key.NewBinding(key.WithKeys("left"))
	input.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("shift+enter", "alt+enter", "ctrl+j"))
	// The composer renders its own lines, so a textarea selection would be
	// invisible yet still replaced by the next keystroke. Keep it unreachable.
	for _, b := range []*key.Binding{
		&input.KeyMap.SelectCharacterForward, &input.KeyMap.SelectCharacterBackward,
		&input.KeyMap.SelectWordForward, &input.KeyMap.SelectWordBackward,
		&input.KeyMap.SelectLineUp, &input.KeyMap.SelectLineDown,
		&input.KeyMap.SelectAll, &input.KeyMap.CopySelection,
	} {
		b.SetEnabled(false)
	}
	// The composer applies bash/fish word editing itself (word_edit.go), so the
	// textarea's whitespace-delimited word bindings must never fire.
	for _, b := range []*key.Binding{
		&input.KeyMap.DeleteWordBackward, &input.KeyMap.DeleteWordForward,
		&input.KeyMap.WordBackward, &input.KeyMap.WordForward,
	} {
		b.SetEnabled(false)
	}
	input.Focus()
	return input
}

type overlayKeyHandler interface {
	matches(*Model) bool
	handle(*Model, tea.KeyPressMsg) tea.Cmd
}

type overlayKeyHandlerFunc struct {
	match func(*Model) bool
	apply func(*Model, tea.KeyPressMsg) tea.Cmd
}

func (h overlayKeyHandlerFunc) matches(m *Model) bool {
	return h.match(m)
}

func (h overlayKeyHandlerFunc) handle(m *Model, msg tea.KeyPressMsg) tea.Cmd {
	return h.apply(m, msg)
}

var overlayKeyHandlers = []overlayKeyHandler{
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.delegateCancelModal.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleDelegateCancelModalKey(msg)
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.modelPicker.IsOpen() && m.modelPicker.IsWorkflowHandoff() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleModelPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.workflowHandoff.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleWorkflowHandoffModalKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.worktreeCleanupModal.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleWorktreeCleanupModalKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.exitModal.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleExitModalKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.orchestrationConfirm.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleOrchestrationConfirmModalKey(msg)
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.modelSwitchConfirm.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			m.handleModelSwitchConfirmModalKey(msg)
			return nil
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.slashOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleSlashOverlayKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.fileList.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.fileList, cmd = m.fileList.Update(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.mcpOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.mcpOverlay, cmd = m.mcpOverlay.Update(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.lspOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.lspOverlay, cmd = m.lspOverlay.Update(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.devLogOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.devLogOverlay, cmd = m.devLogOverlay.Update(msg, m.devLog.entries, m.devLogLineCount())
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.usageOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			var cmd tea.Cmd
			m.usageOverlay, cmd = m.usageOverlay.Update(msg)
			if m.usageOverlay.IsOpen() && m.usageOverlay.refreshing() {
				if tickCmd := m.ensureTicking(); tickCmd != nil {
					return tea.Batch(cmd, tickCmd)
				}
			}
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.contextOverlay.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_ = m.handleContextOverlayKey(msg)
			return nil
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.filePicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleFilePickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.sessionPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleSessionPickerKey(msg)
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.subAgentPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleSubAgentPickerKey(msg)
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.oneshotResumePicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleOneshotResumePickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.planPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handlePlanPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.accentPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleAccentPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.modelPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleModelPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.reasoningPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleReasoningPickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.profilePicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			_, cmd := m.handleProfilePickerKey(msg)
			return cmd
		},
	},
	overlayKeyHandlerFunc{
		match: func(m *Model) bool { return m.orchestrationPicker.IsOpen() },
		apply: func(m *Model, msg tea.KeyPressMsg) tea.Cmd {
			return m.handleOrchestrationPickerKey(msg)
		},
	},
}

func resolveTheme(name string) theme.Theme {
	if name == "" {
		return theme.Default()
	}
	t, err := theme.Get(name)
	if err != nil {
		fmt.Fprintf(os.Stderr, "theme not found: %s, using default\n", name)
		return theme.Default()
	}
	if t == nil {
		return theme.Default()
	}
	return t
}

func (m *Model) configureModelState(cfg Config, accentHex string) {
	m.primaryModel = strings.TrimSpace(cfg.Model)
	m.currentModelAlias = strings.TrimSpace(cfg.CurrentModelAlias)
	m.ordinaryModelAlias = m.currentModelAlias
	m.status.model = m.primaryModel
	m.status.reasoning = m.reasoningLabels[m.currentModelAlias]
	m.sidebar.model = m.primaryModel
	m.sidebar.version = cfg.Version
	m.sidebar.profile = strings.TrimSpace(cfg.ProfileName)
	m.profileNames = cfg.ProfileNames
	m.profilePreviews = cfg.ProfilePreviews
	m.sidebar.contextBudget = m.contextBudgetForModel(m.sidebar.model)
	m.sidebar.reasoning = m.reasoningLabels[m.currentModelAlias]
	m.sidebar.provider = strings.TrimSpace(cfg.ProviderBaseURL)
	m.sidebar.providerName = strings.TrimSpace(cfg.ProviderName)
	m.sidebar.maxTurns = cfg.MaxTurns
	m.sidebar.homeDir = strings.TrimSpace(cfg.HomeDir)
	m.sidebar.workingDir = strings.TrimSpace(cfg.WorkingDir)
	m.sidebar.execMode = m.mode
	m.status.execMode = m.mode
	m.sidebar.sandboxStatus = cfg.SandboxStatus
	m.status.sandboxStatus = cfg.SandboxStatus
	m.subAgentsEnabled = cfg.SubAgentsEnabled
	m.orchestrationLevel = config.OrchestrationLevel(cfg.OrchestrationLevel)
	if cfg.SubAgentsEnabled {
		m.sidebar.orchestrationLevel = cfg.OrchestrationLevel
	} else {
		m.sidebar.orchestrationLevel = ""
	}
	if cfg.SandboxStatus == "active" {
		if notice := strings.TrimSpace(cfg.SandboxActiveNotice); notice != "" {
			m.content.AppendLine(fmt.Sprintf("status: %s", notice))
		}
	} else if cfg.SandboxStatus != "" {
		var msg string
		switch cfg.SandboxStatus {
		case "unavailable":
			msg = fmt.Sprintf("sandbox unavailable: %s. Bash and subprocess tools run unsandboxed.", cfg.SandboxDetail)
		case "bypassed":
			msg = "sandbox bypassed: running with --unsafe or sandbox.enabled=false. Bash and subprocess tools run unsandboxed."
			if cfg.SandboxDisabledBy == config.SandboxDisabledByCLISet {
				msg = "sandbox bypassed by --set sandbox.enabled=false. Bash and subprocess tools run unsandboxed."
			}
		}
		if msg != "" {
			m.content.AppendLine(fmt.Sprintf("status: %s", msg))
		}
	}
	for _, line := range mcpStartupWarnings(m.mcpServers, m.mcpEnabled) {
		m.content.AppendNotice(noticeWarn, line, "")
	}
	for _, warning := range cfg.ConfigWarnings {
		m.content.AppendNotice(noticeWarn, warning, "")
	}
	// Seed the failure-warning dedupe with servers the startup snapshot already
	// surfaced, so a later status event carrying the same failure does not warn
	// twice. Async connect starts every server as connecting, so this is empty
	// on the interactive path and the first resolved failure warns once.
	m.mcpWarned = make(map[string]bool)
	for _, s := range m.mcpServers {
		if mcpFailureState(s.State) {
			m.mcpWarned[s.Name] = true
		}
	}
	m.content.modelBadge = func(backend string) (string, string) {
		return resolveModelBadge(backend, m.modelBackendAlias, m.reasoningLabels)
	}
	m.content.modelAliasBadge = func(alias string) (string, string) {
		return alias, m.reasoningLabels[alias]
	}
	m.content.styles = m.styles
	m.content.skillNames = m.skillNames
	m.content.mcpToolOrigins = m.mcpToolOrigins
	m.content.setGlamourStyleSheet(accentHex, m.styles.Palette)
	m.content.collapseState = make(map[int]bool)
	m.content.showThinking = m.showThinking
	m.content.workingDir = m.sidebar.workingDir
	m.content.homeDir = m.sidebar.homeDir
	m.sidebar.styles = m.styles
	m.status.styles = m.styles
	m.activity = newActivityState(m.styles)

	m.syncSidebar()
	m.layout()

	m.applyInputStyles()
	m.input.Focus()
	m.initializeOverlays(cfg)
	if m.notifier != nil {
		if ok, reason := m.notifier.Availability(); !ok {
			m.content.AppendUser(fmt.Sprintf("desktop notifications: %s", reason))
		}
	}
}

func (m *Model) initializeOverlays(cfg Config) {

	m.fileList = newFileListOverlay(m.styles)
	m.mcpOverlay = newMCPOverlay(m.styles)
	m.lspOverlay = newLSPOverlay(m.styles)
	m.devLogOverlay = newDevLogOverlay(m.styles)
	m.devLog.sink = cfg.Diagnostics
	m.seedDevLogWarnings(cfg.DevLogWarnings)
	m.usageOverlay = newUsageOverlay(m.styles, cfg.Quota, cfg.QuotaRefreshInterval)
	m.filePicker = newFilePickerOverlay(m.styles)
	m.filePicker.width = m.width
	m.filePicker.height = m.height

	m.sessionPicker = newSessionPickerOverlay(m.styles)
	m.sessionPicker.width = m.width
	m.sessionPicker.height = m.height
	m.subAgentPicker = newSubAgentPickerOverlay(m.styles)
	m.subAgentPicker.width = m.width
	m.subAgentPicker.height = m.height
	m.sessionStore = cfg.SessionStore

	m.oneshotResumePicker = newOneshotResumePickerOverlay(m.styles)
	m.oneshotResumePicker.width = m.width
	m.oneshotResumePicker.height = m.height

	m.modelPicker = newModelPickerOverlay(m.styles)
	m.modelPicker.width = m.width
	m.modelPicker.height = m.height

	m.reasoningPicker = newReasoningPickerOverlay(m.styles)
	m.reasoningPicker.width = m.width
	m.reasoningPicker.height = m.height

	m.planPicker = newPlanPickerOverlay(m.styles)
	m.planPicker.width = m.width
	m.planPicker.height = m.height

	m.accentPicker = newAccentPickerOverlay(m.styles)
	m.accentPicker.width = m.width
	m.accentPicker.height = m.height

	m.profilePicker = newProfilePickerOverlay(m.styles)
	m.profilePicker.width = m.width
	m.profilePicker.height = m.height

	m.slashOverlay = newSlashOverlay(m.styles)
	m.slashOverlay.width = m.width
	m.slashOverlay.height = m.height

	m.workflowHandoff = workflowHandoffModalState{}
}

// seedDevLogWarnings records startup warnings that belong only in the developer
// error log. It runs once per model, after the diagnostics sink is attached, so
// seeded entries also reach the internal stream. Callers pass fixed text: a
// seeded warning never restates a configured value.
func (m *Model) seedDevLogWarnings(warnings []string) {
	for _, warning := range warnings {
		m.recordDevLog(devLogParams{Severity: devLogWarning, Source: "config", Message: warning})
	}
}

func tickCmd() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg {
		return tickMsg{}
	})
}

func composerBlinkCmd() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg {
		return composerBlinkMsg{}
	})
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	m.composerBlinking = true
	m.composerBlinkOn = true
	cmds := []tea.Cmd{m.input.Focus(), tickCmd(), composerBlinkCmd(), gitRefreshCmd(m.git)}
	if m.external != nil {
		cmds = append(cmds, waitForExternalMsg(m.external))
	}
	if q := m.usageOverlay.quota; q != nil {
		cmds = append(cmds, waitForQuotaUpdate(q.Updates()), loadUsageViewsCmd(q, m.sidebar.providerName))
	}
	if m.resolveReasoningFunc != nil {
		resolve := m.resolveReasoningFunc
		cmds = append(cmds, func() tea.Msg {
			caps, efforts := resolve()
			return modelReasoningResolvedMsg{capabilities: caps, efforts: efforts}
		})
	}
	if m.checkUpdateFunc != nil {
		check := m.checkUpdateFunc
		cmds = append(cmds, func() tea.Msg {
			latest, needs := check()
			return updateCheckResultMsg{latestVersion: latest, available: needs}
		})
	}
	if m.autoReleaseNotes && m.fetchReleaseNotesFunc != nil {
		cmds = append(cmds, m.fetchReleaseNotesCmd(true))
	}
	if m.modelEntriesUpdates != nil {
		cmds = append(cmds, waitForModelEntries(m.modelEntriesUpdates))
	}
	if m.pollLSPStatesFunc != nil {
		m.lspServers = m.pollLSPStatesFunc()
		m.syncSidebar()
	}
	return tea.Batch(cmds...)
}
