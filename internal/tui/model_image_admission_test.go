package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
)

func TestImageAdmissionDisposition(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		paste bool
		want  string
	}{
		{name: "paste", paste: true, want: "paste ignored"},
		{name: "message", paste: false, want: "message not sent; image attachments remain in the draft"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := imageAdmissionDisposition(tt.paste); got != tt.want {
				t.Fatalf("imageAdmissionDisposition(%v) = %q, want %q", tt.paste, got, tt.want)
			}
		})
	}
}

func imageAdmissionTestModel(t *testing.T, subAgentsEnabled bool, vc *agent.VisionCapabilities) *Model {
	t.Helper()
	m := newModel(Config{
		Model:              "text-only",
		ModelNames:         []string{"text-only"},
		Controller:         &testController{},
		SubAgentsEnabled:   subAgentsEnabled,
		VisionCapabilities: vc,
	}, nil)
	return updateModel(t, m, tea.WindowSizeMsg{Width: 300, Height: 24})
}

func TestBlockImageSubmissionNotices(t *testing.T) {
	t.Parallel()
	images := []agent.ImageBlock{{MediaType: "image/png", Data: "image-data"}}
	tests := []struct {
		name             string
		subAgentsEnabled bool
		paste            bool
		images           []agent.ImageBlock
		want             string
	}{
		{
			name:             "paste without sub-agents",
			subAgentsEnabled: false,
			paste:            true,
			want:             "  text-only can't view images and no vision sub-agent is available; paste ignored. Enable sub-agent delegation to analyse images with the \"vision\" agent type.",
		},
		{
			name:             "paste with incapable vision route",
			subAgentsEnabled: true,
			paste:            true,
			want:             "  text-only can't view images and the vision sub-agent's model can't accept them; paste ignored. Set sub_agents.vision to a vision-capable model.",
		},
		{
			name:             "message without sub-agents",
			subAgentsEnabled: false,
			paste:            false,
			images:           images,
			want:             "  text-only can't view images and no vision sub-agent is available; message not sent; image attachments remain in the draft. Enable sub-agent delegation to analyse images with the \"vision\" agent type.",
		},
		{
			name:             "message with incapable vision route",
			subAgentsEnabled: true,
			paste:            false,
			images:           images,
			want:             "  text-only can't view images and the vision sub-agent's model can't accept them; message not sent; image attachments remain in the draft. Set sub_agents.vision to a vision-capable model.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			vc := agent.NewVisionCapabilities(false)
			vc.SetDerived("text-only", agent.VisionIncapable)
			m := imageAdmissionTestModel(t, tt.subAgentsEnabled, vc)

			if !m.blockImageSubmission(tt.images, tt.paste) {
				t.Fatal("blockImageSubmission() = false, want the submission blocked")
			}
			content := stripANSI(m.content.String(300))
			if !strings.Contains(content, tt.want) {
				t.Fatalf("content = %q, want notice %q", content, tt.want)
			}
		})
	}
}

func TestBlockImageSubmissionAllows(t *testing.T) {
	t.Parallel()
	images := []agent.ImageBlock{{MediaType: "image/png", Data: "image-data"}}
	tests := []struct {
		name   string
		paste  bool
		images []agent.ImageBlock
		vc     func() *agent.VisionCapabilities
	}{
		{
			name:  "gate disabled",
			paste: true,
			vc:    func() *agent.VisionCapabilities { return nil },
		},
		{
			name:  "message without images",
			paste: false,
			vc: func() *agent.VisionCapabilities {
				vc := agent.NewVisionCapabilities(false)
				vc.SetDerived("text-only", agent.VisionIncapable)
				return vc
			},
		},
		{
			name:  "capable model",
			paste: true,
			vc: func() *agent.VisionCapabilities {
				vc := agent.NewVisionCapabilities(false)
				vc.SetDerived("text-only", agent.VisionCapable)
				return vc
			},
		},
		{
			name:   "sub-agent route available",
			paste:  false,
			images: images,
			vc: func() *agent.VisionCapabilities {
				vc := agent.NewVisionCapabilities(true)
				vc.SetDerived("text-only", agent.VisionIncapable)
				return vc
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := imageAdmissionTestModel(t, false, tt.vc())
			if m.blockImageSubmission(tt.images, tt.paste) {
				t.Fatal("blockImageSubmission() = true, want the submission allowed")
			}
			if content := m.content.String(300); content != "" {
				t.Fatalf("content = %q, want no admission notice", content)
			}
		})
	}
}
