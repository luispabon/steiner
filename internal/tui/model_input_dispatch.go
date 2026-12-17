package tui

import tea "charm.land/bubbletea/v2"

// inputActionDispatchEntry is one step in the ordered enter-key dispatch.
// Entries are checked in order and the first match wins, mirroring the action
// precedence of the parsed input.
type inputActionDispatchEntry struct {
	match func(inputAction) bool
	apply func(*Model, inputAction) (tea.Model, tea.Cmd)
}

func (m *Model) dispatchInputAction(action inputAction) (tea.Model, tea.Cmd) {
	for _, entry := range inputActionDispatchTable {
		if entry.match(action) {
			return entry.apply(m, action)
		}
	}
	return m, nil
}

var inputActionDispatchTable = []inputActionDispatchEntry{
	{
		match: func(a inputAction) bool { return a.quit },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.beginExitFlow() },
	},
	{
		match: func(a inputAction) bool { return a.clear },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeClearAction() },
	},
	{
		match: func(a inputAction) bool { return a.compaction },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) { return m.executeCompactAction(a) },
	},
	{
		match: func(a inputAction) bool { return a.inspectConfig },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeInspectConfigAction() },
	},
	{
		match: func(a inputAction) bool { return a.openTokenStats },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeOpenTokenStatsAction() },
	},
	{
		match: func(a inputAction) bool { return a.listSkills },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeListSkillsAction() },
	},
	{
		match: func(a inputAction) bool { return a.toggleSkill != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeToggleSkillAction(a.toggleSkill, a.toggleEnable)
		},
	},
	{
		match: func(a inputAction) bool { return a.openModelPicker },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeOpenModelPickerAction() },
	},
	{
		match: func(a inputAction) bool { return a.openAccentPicker },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeOpenAccentPickerAction() },
	},
	{
		match: func(a inputAction) bool { return a.toggleThinking },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeToggleThinkingAction() },
	},
	{
		match: func(a inputAction) bool { return a.setAccent != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) { return m.executeSetAccentAction(a.setAccent) },
	},
	{
		match: func(a inputAction) bool { return a.switchModel != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			m.input.Reset()
			return m.executeModelAction(a.switchModel, nil)
		},
	},
	{
		match: func(a inputAction) bool { return a.openProfilePicker },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeOpenProfilePickerAction() },
	},
	{
		match: func(a inputAction) bool { return a.switchProfile != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			m.input.Reset()
			return m.executeSwitchProfileAction(a.switchProfile)
		},
	},
	{
		match: func(a inputAction) bool { return a.toggleMode },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) {
			return m.executeSetModeAction(m.toggledMode())
		},
	},
	{
		match: func(a inputAction) bool { return a.setMode != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) { return m.executeSetModeAction(a.setMode) },
	},
	{
		match: func(a inputAction) bool { return a.invalidMode != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) { return m.executeInvalidModeAction(a.invalidMode) },
	},
	{
		match: func(a inputAction) bool { return a.showReleaseNotes },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeShowReleaseNotesAction() },
	},
	{
		match: func(a inputAction) bool { return a.setReleaseNotesAuto != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeSetReleaseNotesAutoAction(a.setReleaseNotesAuto)
		},
	},
	{
		match: func(a inputAction) bool { return a.invalidReleaseNotesArg != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeInvalidReleaseNotesArgAction(a.invalidReleaseNotesArg)
		},
	},
	{
		match: func(a inputAction) bool { return a.openOrchestrationPicker },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeOpenOrchestrationPickerAction() },
	},
	{
		match: func(a inputAction) bool { return a.setOrchestrationLevel != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeSetOrchestrationLevelAction(a.setOrchestrationLevel)
		},
	},
	{
		match: func(a inputAction) bool { return a.invalidOrchestrationLevel != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeInvalidOrchestrationLevelAction(a.invalidOrchestrationLevel)
		},
	},
	{
		match: func(a inputAction) bool { return a.listFiles },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) { return m.executeListFilesAction(a.listFilesPath) },
	},
	{
		match: func(a inputAction) bool { return a.showMCP },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeShowMCPAction() },
	},
	{
		match: func(a inputAction) bool { return a.showUsage },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeShowUsageAction() },
	},
	{
		match: func(a inputAction) bool { return a.showLSP },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeShowLSPAction() },
	},
	{
		match: func(a inputAction) bool { return a.showErrors },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeShowErrorsAction() },
	},
	{
		match: func(a inputAction) bool { return a.requestSubAgentPicker },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeRequestSubAgentPickerAction() },
	},
	{
		match: func(a inputAction) bool { return a.requestSessionPicker },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeRequestSessionPickerAction() },
	},
	{
		match: func(a inputAction) bool { return a.requestOneshotResumePicker },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeOneshotResumePickerAction() },
	},
	{
		match: func(a inputAction) bool { return a.forkSession },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeForkSessionAction() },
	},
	{
		match: func(a inputAction) bool { return a.recall },
		apply: func(m *Model, _ inputAction) (tea.Model, tea.Cmd) { return m.executeRecallAction() },
	},
	{
		match: func(a inputAction) bool { return a.invokeSkill != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeInvokeSkillAction(a.invokeSkill, a.invokeSkillArgs)
		},
	},
	{
		match: func(a inputAction) bool { return a.launchOneshotTask != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeLaunchOneshotAction(a.launchOneshotTask)
		},
	},
	{
		match: func(a inputAction) bool { return a.resumeOneshotID != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeResumeOneshotAction(a.resumeOneshotID)
		},
	},
	{
		match: func(a inputAction) bool { return a.imageRetry },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			return m.executeImageRetryAction(a.imageRetryArg)
		},
	},
	{
		match: func(a inputAction) bool { return a.submit != "" },
		apply: func(m *Model, a inputAction) (tea.Model, tea.Cmd) {
			// submit is both the submitted and the displayed prompt text;
			// parseInputWithSkills keeps it equal to handleEnter's trimmed
			// composer value.
			return m.executeSubmitAction(a.submit, a.submit)
		},
	},
}
