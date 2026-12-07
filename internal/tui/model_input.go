package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/interactive"
)

//nolint:gocyclo // command parsing branches intentionally stay explicit
func (m *Model) handleEnter() (tea.Model, tea.Cmd) {
	value := strings.TrimSpace(m.input.Value())
	if m.approval.active {
		return m.executeApprovalDecision(m.selectedApprovalDecision())
	}
	if m.oneshotRunning && !oneshotAllowedAction(value) {
		return m.executeSteerAction(), nil
	}

	action := parseInputWithSkills(value, m.enabledSkills, m.skillNames)
	if action.invokeSkill != "" {
		displayText := "/" + action.invokeSkill
		if action.invokeSkillArgs != "" {
			displayText += " " + action.invokeSkillArgs
		}
		if m.blockImageSubmission(imageBlocksForText(displayText, m.imageMarkers), false) {
			return m, nil
		}
	} else if action.submit != "" && m.blockImageSubmission(imageBlocksForText(action.submit, m.imageMarkers), false) {
		return m, nil
	}
	if value != "" {
		// Any submitted input or command cancels a pending automatic
		// release-notes display.
		m.releaseNotesSuppressed = true
	}

	if action.quit {
		return m.beginExitFlow()
	}
	if action.clear {
		return m.executeClearAction()
	}
	if action.compaction {
		return m.executeCompactAction(action)
	}
	if action.inspectConfig {
		return m.executeInspectConfigAction()
	}
	if action.openTokenStats {
		return m.executeOpenTokenStatsAction()
	}
	if action.listSkills {
		return m.executeListSkillsAction()
	}
	if action.toggleSkill != "" {
		return m.executeToggleSkillAction(action.toggleSkill, action.toggleEnable)
	}
	if action.openModelPicker {
		return m.executeOpenModelPickerAction()
	}
	if action.openAccentPicker {
		return m.executeOpenAccentPickerAction()
	}
	if action.toggleThinking {
		return m.executeToggleThinkingAction()
	}
	if action.setAccent != "" {
		return m.executeSetAccentAction(action.setAccent)
	}
	if action.switchModel != "" {
		m.input.Reset()
		return m.executeModelAction(action.switchModel, nil)
	}
	if action.openProfilePicker {
		return m.executeOpenProfilePickerAction()
	}
	if action.switchProfile != "" {
		m.input.Reset()
		return m.executeSwitchProfileAction(action.switchProfile)
	}
	if action.toggleMode {
		return m.executeSetModeAction(m.toggledMode())
	}
	if action.setMode != "" {
		return m.executeSetModeAction(action.setMode)
	}
	if action.invalidMode != "" {
		return m.executeInvalidModeAction(action.invalidMode)
	}
	if action.showReleaseNotes {
		return m.executeShowReleaseNotesAction()
	}
	if action.setReleaseNotesAuto != "" {
		return m.executeSetReleaseNotesAutoAction(action.setReleaseNotesAuto)
	}
	if action.invalidReleaseNotesArg != "" {
		return m.executeInvalidReleaseNotesArgAction(action.invalidReleaseNotesArg)
	}
	if action.openOrchestrationPicker {
		return m.executeOpenOrchestrationPickerAction()
	}
	if action.setOrchestrationLevel != "" {
		return m.executeSetOrchestrationLevelAction(action.setOrchestrationLevel)
	}
	if action.invalidOrchestrationLevel != "" {
		return m.executeInvalidOrchestrationLevelAction(action.invalidOrchestrationLevel)
	}
	if action.listFiles {
		return m.executeListFilesAction(action.listFilesPath)
	}
	if action.showMCP {
		return m.executeShowMCPAction()
	}
	if action.showUsage {
		return m.executeShowUsageAction()
	}
	if action.showLSP {
		return m.executeShowLSPAction()
	}
	if action.showErrors {
		return m.executeShowErrorsAction()
	}
	if action.requestSubAgentPicker {
		return m.executeRequestSubAgentPickerAction()
	}
	if action.requestSessionPicker {
		return m.executeRequestSessionPickerAction()
	}
	if action.requestOneshotResumePicker {
		return m.executeOneshotResumePickerAction()
	}
	if action.forkSession {
		return m.executeForkSessionAction()
	}
	if action.recall {
		return m.executeRecallAction()
	}
	if action.invokeSkill != "" {
		return m.executeInvokeSkillAction(action.invokeSkill, action.invokeSkillArgs)
	}
	if action.launchOneshotTask != "" {
		return m.executeLaunchOneshotAction(action.launchOneshotTask)
	}
	if action.resumeOneshotID != "" {
		return m.executeResumeOneshotAction(action.resumeOneshotID)
	}
	if action.imageRetry {
		return m.executeImageRetryAction(action.imageRetryArg)
	}
	if action.submit != "" {
		return m.executeSubmitAction(action.submit, value)
	}
	return m, nil
}

func (m *Model) updateSkillState(skill string, enable bool) *Model {
	if m.enabledSkills == nil {
		m.enabledSkills = make(map[string]bool, len(m.skillNames))
	}
	configured := false
	for _, name := range m.skillNames {
		if name == skill {
			configured = true
			break
		}
	}
	if !configured {
		m.content.AppendLine(fmt.Sprintf("status: skill %s is not configured", skill))
		return m
	}

	if enable {
		for _, name := range m.skillNames {
			if name == skill || !m.enabledSkills[name] {
				continue
			}
			m.enabledSkills[name] = false
			m.sendSkillEnabledAction(name, false)
			m.content.AppendLine(fmt.Sprintf("status: skill %s disabled", name))
		}
		if !m.enabledSkills[skill] {
			m.enabledSkills[skill] = true
			m.sendSkillEnabledAction(skill, true)
			m.content.AppendLine(fmt.Sprintf("status: skill %s enabled", skill))
		}
		return m
	}

	if m.enabledSkills[skill] {
		m.enabledSkills[skill] = false
		m.sendSkillEnabledAction(skill, false)
		m.content.AppendLine(fmt.Sprintf("status: skill %s disabled", skill))
	}
	return m
}

func (m *Model) sendSkillEnabledAction(skill string, enabled bool) {
	if m.controller == nil {
		return
	}
	if err := m.controller.Handle(context.Background(), interactive.SetSkillEnabled{Name: skill, Enabled: enabled}); err != nil {
		m.appendError(err)
	}
}

// buildSlashOverlayItems builds a list of all available slash commands and skills for the overlay.
func (m *Model) buildSlashOverlayItems() []slashOverlayItem {
	return projectOverlayItems(m.oneshotRunning, m.skillNames, m.skillDescriptions)
}
