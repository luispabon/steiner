package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
)

// imageAdmissionDisposition describes how a blocked paste or message
// submission was handled for the image admission notice.
func imageAdmissionDisposition(paste bool) string {
	if paste {
		return "paste ignored"
	}
	return "message not sent; image attachments remain in the draft"
}

func (m *Model) admissionModelAlias() string {
	if !m.oneshotRunning {
		if m.rootTurnActive && strings.TrimSpace(m.ordinaryModelAlias) != "" {
			return m.ordinaryModelAlias
		}
		if reader, ok := m.controller.(currentModelAliasProvider); ok {
			if alias := strings.TrimSpace(reader.CurrentModelAlias()); alias != "" {
				return alias
			}
		}
		if alias := strings.TrimSpace(m.ordinaryModelAlias); alias != "" {
			return alias
		}
	}
	return m.primaryModel
}

// handlePasteKey handles Ctrl-V: blocks the paste with an inline notice when
// the current model can't view images and images cannot be routed to a vision
// sub-agent, otherwise proceeds with the normal clipboard paste.
func (m *Model) handlePasteKey() (tea.Model, tea.Cmd) {
	if m.blockImageSubmission(nil, true) {
		return m, nil
	}
	return m, pasteImageCmd(m.imageStore)
}

func (m *Model) blockImageSubmission(images []agent.ImageBlock, paste bool) bool {
	if (!paste && len(images) == 0) || m.visionCapabilities == nil ||
		m.visionCapabilities.Get(m.admissionModelAlias()) != agent.VisionIncapable ||
		m.visionCapabilities.SubAgentConfigured() {
		return false
	}
	var notice string
	alias := m.admissionModelAlias()
	if m.subAgentsEnabled {
		notice = fmt.Sprintf("  %s can't view images and the vision sub-agent's model can't accept them; %s. Set sub_agents.vision to a vision-capable model.", alias, imageAdmissionDisposition(paste))
	} else {
		notice = fmt.Sprintf("  %s can't view images and no vision sub-agent is available; %s. Enable sub-agent delegation to analyse images with the \"vision\" agent type.", alias, imageAdmissionDisposition(paste))
	}
	m.content.AppendLine(notice)
	m.syncViewport()
	return true
}
