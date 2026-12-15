package acp

import (
	"context"
	"errors"
	"reflect"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/interactive"
)

func commandTextBlock(text string) sdk.ContentBlock {
	return sdk.ContentBlock{Text: &sdk.ContentBlockText{Type: "text", Text: text}}
}

func commandImageBlock() sdk.ContentBlock {
	return sdk.ContentBlock{Image: &sdk.ContentBlockImage{Type: "image", Data: "AA==", MimeType: "image/png"}}
}

type commandTestActions struct {
	actions     []interactive.Action
	handleErr   error
	invocations []interactive.SkillInvocation
	invokeErr   error
	skills      []string
	calls       int
}

func (a *commandTestActions) Handle(_ context.Context, action interactive.Action) error {
	a.calls++
	a.actions = append(a.actions, action)
	return a.handleErr
}

func (a *commandTestActions) InvokeSkill(_ context.Context, in interactive.SkillInvocation) error {
	a.calls++
	a.invocations = append(a.invocations, in)
	return a.invokeErr
}

func (a *commandTestActions) Skills() []string { return a.skills }

type commandTestReplier struct {
	replies []string
}

func (r *commandTestReplier) Reply(_ context.Context, text string) {
	r.replies = append(r.replies, text)
}

func TestPublishedCommandsListsSkillsThenBuiltins(t *testing.T) {
	commands := publishedCommands([]skillInfo{
		{Name: "review", Description: "Review changes"},
		{Name: "plan", Description: "Plan work"},
	})
	want := []struct {
		name        string
		description string
		hint        string
	}{
		{"plan", "Plan work", skillArgumentHint},
		{"review", "Review changes", skillArgumentHint},
		{"compact", "Compact the conversation context", ""},
		{"stop", "Stop the active run", ""},
		{"cancel-subagents", "Cancel all active sub-agents", ""},
		{"profile", "Switch the active profile", profileArgumentHint},
		{"model", "Switch the active model", modelArgumentHint},
	}
	if len(commands) != len(want) {
		t.Fatalf("publishedCommands() returned %d commands, want %d", len(commands), len(want))
	}
	for i, w := range want {
		got := commands[i]
		if got.Name != w.name || got.Description != w.description {
			t.Errorf("command %d = (%q, %q), want (%q, %q)", i, got.Name, got.Description, w.name, w.description)
		}
		if w.hint == "" {
			if got.Input != nil {
				t.Errorf("command %q input = %#v, want nil", w.name, got.Input)
			}
			continue
		}
		if got.Input == nil || got.Input.Unstructured == nil || got.Input.Unstructured.Hint != w.hint {
			t.Errorf("command %q input hint = %#v, want %q", w.name, got.Input, w.hint)
		}
	}
}

func TestPublishedCommandsSkipsCollidingAndDuplicateSkills(t *testing.T) {
	commands := publishedCommands([]skillInfo{
		{Name: commandCompact, Description: "collides with compact"},
		{Name: commandProfile, Description: "collides with profile"},
		{Name: "plan", Description: "first"},
		{Name: "plan", Description: "second"},
		{Name: "  ", Description: "blank"},
		{Name: "review"},
	})
	var names []string
	for _, command := range commands {
		names = append(names, command.Name)
	}
	want := []string{"plan", "review", commandCompact, commandStop, commandCancelSubagents, commandProfile, commandModel}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("published names = %v, want %v", names, want)
	}
	if commands[0].Description != "first" {
		t.Errorf("plan description = %q, want first occurrence", commands[0].Description)
	}
	if commands[1].Description != "" {
		t.Errorf("review description = %q, want empty", commands[1].Description)
	}
}

func TestParsePromptCommand(t *testing.T) {
	published := newCommandSet(publishedCommands([]skillInfo{{Name: "plan", Description: "Plan work"}}))
	tests := []struct {
		name   string
		blocks []sdk.ContentBlock
		want   parsedCommand
		wantOK bool
	}{
		{"exact stop", []sdk.ContentBlock{commandTextBlock("/stop")}, parsedCommand{Name: "stop"}, true},
		{"leading whitespace", []sdk.ContentBlock{commandTextBlock("  \t/stop\n")}, parsedCommand{Name: "stop"}, true},
		{"command with args", []sdk.ContentBlock{commandTextBlock("/profile work")}, parsedCommand{Name: "profile", Args: "work"}, true},
		{"skill with args", []sdk.ContentBlock{commandTextBlock("/plan fix the bug")}, parsedCommand{Name: "plan", Args: "fix the bug"}, true},
		{"tab separates args", []sdk.ContentBlock{commandTextBlock("/model\tgpt-5")}, parsedCommand{Name: "model", Args: "gpt-5"}, true},
		{"args keep internal spacing", []sdk.ContentBlock{commandTextBlock("/plan   one  two  ")}, parsedCommand{Name: "plan", Args: "one  two"}, true},
		{"unknown name", []sdk.ContentBlock{commandTextBlock("/foo bar")}, parsedCommand{}, false},
		{"prefix of published name", []sdk.ContentBlock{commandTextBlock("/stopping")}, parsedCommand{}, false},
		{"case mismatch", []sdk.ContentBlock{commandTextBlock("/STOP")}, parsedCommand{}, false},
		{"no leading slash", []sdk.ContentBlock{commandTextBlock("stop")}, parsedCommand{}, false},
		{"slash only", []sdk.ContentBlock{commandTextBlock("/")}, parsedCommand{}, false},
		{"space after slash", []sdk.ContentBlock{commandTextBlock("/ stop")}, parsedCommand{}, false},
		{"empty text", []sdk.ContentBlock{commandTextBlock("   ")}, parsedCommand{}, false},
		{"no blocks", nil, parsedCommand{}, false},
		{"non-text first block", []sdk.ContentBlock{commandImageBlock(), commandTextBlock("/stop")}, parsedCommand{}, false},
		{"first text then image", []sdk.ContentBlock{commandTextBlock("/stop"), commandImageBlock()}, parsedCommand{Name: "stop"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := parsePromptCommand(tt.blocks, published)
			if ok != tt.wantOK || got != tt.want {
				t.Errorf("parsePromptCommand() = (%#v, %v), want (%#v, %v)", got, ok, tt.want, tt.wantOK)
			}
		})
	}
	if _, ok := parsePromptCommand([]sdk.ContentBlock{commandTextBlock("/stop")}, nil); ok {
		t.Error("parsePromptCommand() with empty published set = ok, want not a command")
	}
}

func TestInteractiveCommandActionsWithoutSession(t *testing.T) {
	actions := interactiveCommandActions{}
	if err := actions.Handle(context.Background(), interactive.InterruptActiveRun{}); !errors.Is(err, errSessionRuntimeUnavailable) {
		t.Errorf("Handle() error = %v, want %v", err, errSessionRuntimeUnavailable)
	}
	if err := actions.InvokeSkill(context.Background(), interactive.SkillInvocation{Name: "plan"}); !errors.Is(err, errSessionRuntimeUnavailable) {
		t.Errorf("InvokeSkill() error = %v, want %v", err, errSessionRuntimeUnavailable)
	}
	if got := actions.Skills(); got != nil {
		t.Errorf("Skills() = %v, want nil", got)
	}
	if commandActionsFromHost(nil) != nil {
		t.Error("commandActionsFromHost(nil) != nil")
	}
	if commandActionsFromHost(&promptTestHost{}) != nil {
		t.Error("commandActionsFromHost(host without session) != nil")
	}
}

func TestProtocolCommandReplierHandlesNilProtocol(t *testing.T) {
	replier := protocolCommandReplier{}
	replier.Reply(context.Background(), "message")
	if err := replyControlCommand(context.Background(), &commandTestActions{}, replier, parsedCommand{Name: commandStop}); err != nil {
		t.Fatalf("replyControlCommand() error = %v", err)
	}
}
