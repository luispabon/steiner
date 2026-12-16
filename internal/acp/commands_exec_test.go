package acp

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

func TestRunControlCommand(t *testing.T) {
	tests := []struct {
		name       string
		cmd        parsedCommand
		wantAction interactive.Action
		wantReply  string
	}{
		{"stop", parsedCommand{Name: commandStop}, interactive.InterruptActiveRun{}, "Stopped the active run."},
		{"cancel subagents", parsedCommand{Name: commandCancelSubagents}, interactive.CancelAllDelegates{}, "Cancelled all active sub-agents."},
		{"profile", parsedCommand{Name: commandProfile, Args: "work"}, interactive.SwitchProfile{Name: "work"}, "Switched profile to work."},
		{"model", parsedCommand{Name: commandModel, Args: "claude-sonnet"}, interactive.SwitchModel{Name: "claude-sonnet"}, "Switched model to claude-sonnet."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actions := &commandTestActions{}
			reply, err := runControlCommand(context.Background(), actions, tt.cmd)
			if err != nil {
				t.Fatalf("runControlCommand() error = %v", err)
			}
			if reply != tt.wantReply {
				t.Errorf("runControlCommand() reply = %q, want %q", reply, tt.wantReply)
			}
			if len(actions.actions) != 1 || !reflect.DeepEqual(actions.actions[0], tt.wantAction) {
				t.Fatalf("actions = %#v, want [%#v]", actions.actions, tt.wantAction)
			}
			if len(actions.invocations) != 0 {
				t.Errorf("invocations = %#v, want none", actions.invocations)
			}
		})
	}
}

func TestRunControlCommandRejectsInvalidArguments(t *testing.T) {
	tests := []struct {
		name      string
		cmd       parsedCommand
		wantReply string
	}{
		{"stop takes arguments", parsedCommand{Name: commandStop, Args: "now"}, "/stop takes no arguments"},
		{"cancel-subagents takes arguments", parsedCommand{Name: commandCancelSubagents, Args: "all"}, "/cancel-subagents takes no arguments"},
		{"profile missing argument", parsedCommand{Name: commandProfile}, "/profile requires a profile name"},
		{"profile blank argument", parsedCommand{Name: commandProfile, Args: "   "}, "/profile requires a profile name"},
		{"model missing argument", parsedCommand{Name: commandModel}, "/model requires a model name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actions := &commandTestActions{}
			reply, err := runControlCommand(context.Background(), actions, tt.cmd)
			if err == nil {
				t.Fatal("runControlCommand() error = nil, want validation error")
			}
			if reply != tt.wantReply || reply != err.Error() {
				t.Errorf("reply = %q, err = %q, want %q", reply, err, tt.wantReply)
			}
			if actions.calls != 0 {
				t.Errorf("action calls = %d, want 0", actions.calls)
			}
		})
	}
}

func TestRunControlCommandActionErrorsStayOneLine(t *testing.T) {
	tests := []struct {
		cmd       parsedCommand
		wantReply string
	}{
		{parsedCommand{Name: commandStop}, "/stop failed: boom second line"},
		{parsedCommand{Name: commandCancelSubagents}, "/cancel-subagents failed: boom second line"},
		{parsedCommand{Name: commandProfile, Args: "work"}, "/profile failed: boom second line"},
		{parsedCommand{Name: commandModel, Args: "alias"}, "/model failed: boom second line"},
	}
	for _, tt := range tests {
		t.Run(tt.cmd.Name, func(t *testing.T) {
			handleErr := errors.New("boom\nsecond line")
			actions := &commandTestActions{handleErr: handleErr}
			reply, err := runControlCommand(context.Background(), actions, tt.cmd)
			if !errors.Is(err, handleErr) {
				t.Fatalf("error = %v, want wrapped %v", err, handleErr)
			}
			if reply != tt.wantReply {
				t.Errorf("reply = %q, want %q", reply, tt.wantReply)
			}
			if strings.Contains(reply, "\n") {
				t.Errorf("reply %q contains a newline", reply)
			}
			if len(actions.actions) != 1 {
				t.Errorf("actions = %#v, want one attempted action", actions.actions)
			}
		})
	}
}

func TestRunControlCommandRejectsNonControlAndUnavailableRuntime(t *testing.T) {
	actions := &commandTestActions{}
	reply, err := runControlCommand(context.Background(), actions, parsedCommand{Name: commandCompact})
	if reply != "" {
		t.Errorf("reply = %q, want empty", reply)
	}
	if !errors.Is(err, errNotControlCommand) {
		t.Fatalf("error = %v, want %v", err, errNotControlCommand)
	}
	if actions.calls != 0 {
		t.Errorf("action calls = %d, want 0", actions.calls)
	}

	reply, err = runControlCommand(context.Background(), nil, parsedCommand{Name: commandStop})
	wantReply := "/stop failed: " + errSessionRuntimeUnavailable.Error()
	if reply != wantReply {
		t.Errorf("reply = %q, want %q", reply, wantReply)
	}
	if !errors.Is(err, errSessionRuntimeUnavailable) {
		t.Fatalf("error = %v, want %v", err, errSessionRuntimeUnavailable)
	}
}

func TestReplyControlCommandSendsOneLineReply(t *testing.T) {
	actions := &commandTestActions{}
	replier := &commandTestReplier{}
	if err := replyControlCommand(context.Background(), actions, replier, parsedCommand{Name: commandProfile, Args: "work"}); err != nil {
		t.Fatalf("replyControlCommand() error = %v", err)
	}
	if !reflect.DeepEqual(replier.replies, []string{"Switched profile to work."}) {
		t.Errorf("replies = %v, want profile switch confirmation", replier.replies)
	}

	handleErr := errors.New("no such profile")
	failActions := &commandTestActions{handleErr: handleErr}
	failReplier := &commandTestReplier{}
	err := replyControlCommand(context.Background(), failActions, failReplier, parsedCommand{Name: commandProfile, Args: "missing"})
	if !errors.Is(err, handleErr) {
		t.Fatalf("error = %v, want wrapped %v", err, handleErr)
	}
	if !reflect.DeepEqual(failReplier.replies, []string{"/profile failed: no such profile"}) {
		t.Errorf("replies = %v, want one error reply", failReplier.replies)
	}
}

func TestOwnedCommandSubmissionCompact(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name        string
		cmd         parsedCommand
		wantActions []interactive.Action
	}{
		{
			name:        "submits manual compaction",
			cmd:         parsedCommand{Name: commandCompact},
			wantActions: []interactive.Action{interactive.TriggerManualCompaction{}},
		},
		{
			name:        "passes steering argument",
			cmd:         parsedCommand{Name: commandCompact, Args: "focus on tests"},
			wantActions: []interactive.Action{interactive.TriggerManualCompaction{Steering: "focus on tests"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actions := &commandTestActions{}
			submit, ok := ownedCommandSubmissionWithCompletion(ctx, actions, tt.cmd, nil, nil)
			if !ok || submit == nil {
				t.Fatalf("ownedCommandSubmissionWithCompletion() ok = %v, submit nil = %v, want submit callback", ok, submit == nil)
			}
			if err := submit("acp-1"); err != nil {
				t.Fatalf("submit() error = %v", err)
			}
			if !reflect.DeepEqual(actions.actions, tt.wantActions) {
				t.Fatalf("actions = %#v, want %#v", actions.actions, tt.wantActions)
			}
		})
	}
	t.Run("propagates handle error", func(t *testing.T) {
		handleErr := errors.New("compact failed")
		actions := &commandTestActions{handleErr: handleErr}
		submit, _ := ownedCommandSubmissionWithCompletion(ctx, actions, parsedCommand{Name: commandCompact}, nil, nil)
		if err := submit("acp-1"); !errors.Is(err, handleErr) {
			t.Fatalf("submit() error = %v, want %v", err, handleErr)
		}
	})
}

func TestOwnedCommandSubmissionSkill(t *testing.T) {
	ctx := context.Background()
	image := agent.ImageBlock{MediaType: "image/png", Data: "AA=="}
	t.Run("submits invocation with submission id", func(t *testing.T) {
		actions := &commandTestActions{skills: []string{"plan", "review"}}
		submit, ok := ownedCommandSubmissionWithCompletion(ctx, actions, parsedCommand{Name: "plan", Args: "fix the bug"}, nil, []agent.ImageBlock{image})
		if !ok || submit == nil {
			t.Fatalf("ownedCommandSubmissionWithCompletion() ok = %v, submit nil = %v, want submit callback", ok, submit == nil)
		}
		if err := submit("acp-7"); err != nil {
			t.Fatalf("submit() error = %v", err)
		}
		want := []interactive.SkillInvocation{{Name: "plan", Args: "fix the bug", Images: []agent.ImageBlock{image}, SubmissionID: "acp-7"}}
		if !reflect.DeepEqual(actions.invocations, want) {
			t.Fatalf("invocations = %#v, want %#v", actions.invocations, want)
		}
		if len(actions.actions) != 0 {
			t.Errorf("actions = %#v, want none", actions.actions)
		}
	})
	t.Run("matches exact skill name", func(t *testing.T) {
		actions := &commandTestActions{skills: []string{"plan", "review"}}
		submit, ok := ownedCommandSubmissionWithCompletion(ctx, actions, parsedCommand{Name: "review"}, nil, nil)
		if !ok || submit == nil {
			t.Fatalf("ownedCommandSubmissionWithCompletion() ok = %v, submit nil = %v, want submit callback", ok, submit == nil)
		}
		if err := submit("acp-8"); err != nil {
			t.Fatalf("submit() error = %v", err)
		}
		want := []interactive.SkillInvocation{{Name: "review", SubmissionID: "acp-8"}}
		if !reflect.DeepEqual(actions.invocations, want) {
			t.Fatalf("invocations = %#v, want %#v", actions.invocations, want)
		}
	})
	t.Run("queued warnings count as accepted", func(t *testing.T) {
		actions := &commandTestActions{
			skills:    []string{"plan"},
			invokeErr: &interactive.SkillInvocationQueuedError{Err: errors.New("mode switch failed")},
		}
		submit, _ := ownedCommandSubmissionWithCompletion(ctx, actions, parsedCommand{Name: "plan"}, nil, nil)
		if err := submit("acp-9"); err != nil {
			t.Fatalf("submit() error = %v, want nil for queued warnings", err)
		}
	})
	t.Run("propagates invoke error", func(t *testing.T) {
		invokeErr := errors.New("skill submission failed")
		actions := &commandTestActions{skills: []string{"plan"}, invokeErr: invokeErr}
		submit, _ := ownedCommandSubmissionWithCompletion(ctx, actions, parsedCommand{Name: "plan"}, nil, nil)
		if err := submit("acp-10"); !errors.Is(err, invokeErr) {
			t.Fatalf("submit() error = %v, want %v", err, invokeErr)
		}
	})
}

func TestOwnedCommandSubmissionRejectsNonOwned(t *testing.T) {
	ctx := context.Background()
	actions := &commandTestActions{skills: []string{"plan", commandStop, commandModel}}
	tests := []struct {
		name    string
		actions commandActions
		cmd     parsedCommand
	}{
		{"disabled skill", actions, parsedCommand{Name: "security-audit"}},
		{"unknown command", actions, parsedCommand{Name: "foo"}},
		{"control stop", actions, parsedCommand{Name: commandStop}},
		{"control model beats skill", actions, parsedCommand{Name: commandModel, Args: "alias"}},
		{"nil actions", nil, parsedCommand{Name: "plan"}},
		{"nil actions compact", nil, parsedCommand{Name: commandCompact}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			submit, ok := ownedCommandSubmissionWithCompletion(ctx, tt.actions, tt.cmd, nil, nil)
			if ok || submit != nil {
				t.Fatalf("ownedCommandSubmissionWithCompletion() ok = %v, submit nil = %v, want (nil, false)", ok, submit == nil)
			}
		})
	}
	if actions.calls != 0 {
		t.Errorf("action calls = %d, want 0", actions.calls)
	}
}

func TestOwnedCommandSubmissionFitsOwnershipAdmit(t *testing.T) {
	ctx := context.Background()
	t.Run("skill settles when acknowledged", func(t *testing.T) {
		actions := &commandTestActions{skills: []string{"plan"}}
		submit, ok := ownedCommandSubmissionWithCompletion(ctx, actions, parsedCommand{Name: "plan", Args: "go"}, nil, nil)
		if !ok {
			t.Fatal("ownedCommandSubmissionWithCompletion() ok = false")
		}
		own := newPromptOwnership(promptOwnershipConfig{})
		entry := own.admit(ctx, submit, nil)
		if entry.id == "" {
			t.Fatal("admit returned empty entry id")
		}
		if len(actions.invocations) != 1 || actions.invocations[0].SubmissionID != entry.id {
			t.Fatalf("invocations = %#v, want one carrying submission id %q", actions.invocations, entry.id)
		}
		own.observe(output.NewUserInputEventWithSubmission("/plan go", "", nil, entry.id))
		own.observe(output.NewConversationStateEvent("idle", false, 0, false))
		select {
		case res := <-entry.done:
			if res.err != nil || res.outcome != outcomeEndTurn {
				t.Fatalf("settled result = %#v, want end_turn", res)
			}
		default:
			t.Fatal("ownership entry did not settle after acknowledgement and idle")
		}
		own.close()
	})
	t.Run("compact submit runs under admission", func(t *testing.T) {
		actions := &commandTestActions{}
		submit, ok := ownedCommandSubmissionWithCompletion(ctx, actions, parsedCommand{Name: commandCompact}, nil, nil)
		if !ok {
			t.Fatal("ownedCommandSubmissionWithCompletion() ok = false")
		}
		own := newPromptOwnership(promptOwnershipConfig{})
		own.admit(ctx, submit, nil)
		want := []interactive.Action{interactive.TriggerManualCompaction{}}
		if !reflect.DeepEqual(actions.actions, want) {
			t.Fatalf("actions = %#v, want %#v", actions.actions, want)
		}
		own.close()
	})
}
