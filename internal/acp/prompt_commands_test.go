package acp

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
)

func TestConvertSkillCommandContent(t *testing.T) {
	encoded, raw := pngPromptImage(t, 1, 1)

	text, images, err := convertSkillCommandContent("fix the issue", []sdk.ContentBlock{
		commandTextBlock("extra context"),
		promptResourceLinkBlock("file:///tmp/spec.md"),
		promptTextResourceBlock("file:///tmp/embedded.txt", "embedded body"),
		promptImageBlock("image/png", encoded),
	})
	if err != nil {
		t.Fatalf("convertSkillCommandContent() error = %v", err)
	}
	want := "fix the issue\n\nextra context\n\nReferenced file: " + filepath.FromSlash("/tmp/spec.md") + "\n\n<file uri=\"file:///tmp/embedded.txt\">embedded body</file>"
	if text != want {
		t.Errorf("converted text = %q, want %q", text, want)
	}
	wantImage := agent.ImageBlock{MediaType: "image/png", Data: encoded, Width: 1, Height: 1, SizeBytes: len(raw)}
	if len(images) != 1 || images[0] != wantImage {
		t.Errorf("converted images = %+v, want [%+v]", images, wantImage)
	}
}

func TestConvertSkillCommandContentRejectsInvalidTrailingBlock(t *testing.T) {
	_, _, err := convertSkillCommandContent("args", []sdk.ContentBlock{commandTextBlock("ok"), promptResourceLinkBlock(" ")})
	if err == nil {
		t.Fatal("convertSkillCommandContent() error = nil, want invalid trailing block error")
	}
}

func TestControlCommandTrailingContentIsNotConverted(t *testing.T) {
	blocks := []sdk.ContentBlock{commandTextBlock("/stop"), promptResourceLinkBlock(" ")}
	cmd, isCommand := parsePromptCommand(blocks, newCommandSet(publishedCommands(nil)))
	if !isCommand || cmd.Name != commandStop {
		t.Fatalf("parsePromptCommand() = (%+v, %v), want /stop command", cmd, isCommand)
	}
	if !isBuiltinCommand(cmd.Name) {
		t.Fatalf("/stop recognized as builtin = false")
	}
}

func TestInteractiveActionsSessionMethodsWithoutSession(t *testing.T) {
	actions := interactiveActions{}
	if err := actions.Handle(context.Background(), nil); !errors.Is(err, errSessionRuntimeUnavailable) {
		t.Errorf("Handle() error = %v, want %v", err, errSessionRuntimeUnavailable)
	}
	if err := actions.InvokeSkill(context.Background(), interactive.SkillInvocation{}); !errors.Is(err, errSessionRuntimeUnavailable) {
		t.Errorf("InvokeSkill() error = %v, want %v", err, errSessionRuntimeUnavailable)
	}
	if got := actions.Skills(); got != nil {
		t.Errorf("Skills() = %v, want nil", got)
	}
	if err := actions.Steer(context.Background(), interactive.SteerInput{}); !errors.Is(err, errSessionRuntimeUnavailable) {
		t.Errorf("Steer() error = %v, want %v", err, errSessionRuntimeUnavailable)
	}
	if actions.WithdrawSubmission("id") {
		t.Error("WithdrawSubmission() = true, want false")
	}
	if actions.HandoffSession() != nil {
		t.Error("HandoffSession() != nil")
	}
}
