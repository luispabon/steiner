package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/interactive"
)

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

	return m.dispatchInputAction(action)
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
