package interactive

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/skill"
)

func TestParseSkillInvocation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		text       string
		skillNames []string
		wantName   string
		wantArgs   string
		wantOK     bool
	}{
		{name: "exact", text: "/review", skillNames: []string{"review"}, wantName: "review", wantOK: true},
		{name: "surrounding whitespace trimmed", text: "  /review  \n", skillNames: []string{"review"}, wantName: "review", wantOK: true},
		{name: "args", text: "/review fix the bug", skillNames: []string{"review"}, wantName: "review", wantArgs: "fix the bug", wantOK: true},
		{name: "args trimmed", text: "  /review   fix   the bug  ", skillNames: []string{"review"}, wantName: "review", wantArgs: "fix   the bug", wantOK: true},
		{name: "longer word is not a match", text: "/reviewer", skillNames: []string{"review"}, wantOK: false},
		{name: "hyphen suffix is not a match", text: "/review-fix", skillNames: []string{"review"}, wantOK: false},
		{name: "tab is not a separator", text: "/review\tfix", skillNames: []string{"review"}, wantOK: false},
		{name: "exact longer name resolves", text: "/reviewer arg", skillNames: []string{"review", "reviewer"}, wantName: "reviewer", wantArgs: "arg", wantOK: true},
		{name: "plain text is not a match", text: "review", skillNames: []string{"review"}, wantOK: false},
		{name: "empty text is not a match", text: "   ", skillNames: []string{"review"}, wantOK: false},
		{name: "no skill names", text: "/review", wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name, args, ok := ParseSkillInvocation(tc.text, tc.skillNames)
			if ok != tc.wantOK || name != tc.wantName || args != tc.wantArgs {
				t.Fatalf("ParseSkillInvocation(%q, %v) = (%q, %q, %v), want (%q, %q, %v)", tc.text, tc.skillNames, name, args, ok, tc.wantName, tc.wantArgs, tc.wantOK)
			}
		})
	}
}

func TestSkillExecutionMode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		skill      string
		wantMode   config.ExecutionMode
		wantSwitch bool
	}{
		{"plan", config.ExecutionModePlan, true},
		{"review", config.ExecutionModeBuild, true},
		{"implement", config.ExecutionModeBuild, true},
		{"custom-skill", config.ExecutionModeBuild, true},
		{"security-audit", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.skill, func(t *testing.T) {
			t.Parallel()
			gotMode, gotSwitch := SkillExecutionMode(tt.skill)
			if gotMode != tt.wantMode || gotSwitch != tt.wantSwitch {
				t.Fatalf("SkillExecutionMode(%q) = (%q, %v), want (%q, %v)", tt.skill, gotMode, gotSwitch, tt.wantMode, tt.wantSwitch)
			}
		})
	}
}

func TestSkillInvocationText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   SkillInvocation
		want string
	}{
		{name: "name only", in: SkillInvocation{Name: "review"}, want: "/review"},
		{name: "with args", in: SkillInvocation{Name: "review", Args: "fix it"}, want: "/review fix it"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.in.Text(); got != tc.want {
				t.Fatalf("SkillInvocation%+v.Text() = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestInvokeSkillEnablesExclusivelyAndSubmitsLiteralText(t *testing.T) {
	t.Parallel()
	loader := &fakeSkillLoader{skills: map[string]skill.Skill{
		"review": {Name: "review", Content: "REVIEW BODY"},
		"plan":   {Name: "plan", Content: "PLAN BODY"},
	}}
	runner := &recordingRunner{}
	cfg := guardTestConfig()
	cfg.Modes.Default = config.ExecutionModePlan
	s := testNewSession(t, Dependencies{
		Runner:      runner,
		SkillNames:  []string{"review", "plan"},
		SkillLoader: loader,
		Config:      cfg,
	})
	if err := s.Handle(context.Background(), SetSkillEnabled{Name: "plan", Enabled: true}); err != nil {
		t.Fatalf("enable plan: %v", err)
	}

	if err := s.InvokeSkill(context.Background(), SkillInvocation{Name: "review", Args: "fix the bug"}); err != nil {
		t.Fatalf("InvokeSkill: %v", err)
	}
	waitSettled(t, s)

	if got, want := s.skills.Snapshot(), []string{"review"}; !slices.Equal(got, want) {
		t.Fatalf("enabled skills = %v, want exclusive %v", got, want)
	}
	if got, want := s.Mode(), config.ExecutionModeBuild; got != want {
		t.Fatalf("Mode() = %q, want %q", got, want)
	}
	wantBody := prompt.PrependSkillBlocks([]string{activationBlock(t, "review", "REVIEW BODY")}, "/review fix the bug")
	if wantContent := prompt.ModeNotice(config.ExecutionModeBuild) + "\n\n" + wantBody; runner.lastUserContent(t) != wantContent {
		t.Fatalf("submitted content =\n%q\nwant\n%q", runner.lastUserContent(t), wantContent)
	}
}

func TestInvokeSkillModeRules(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		skill      string
		startMode  config.ExecutionMode
		wantMode   config.ExecutionMode
		wantSwitch bool
	}{
		{name: "plan switches to plan", skill: "plan", startMode: config.ExecutionModeBuild, wantMode: config.ExecutionModePlan, wantSwitch: true},
		{name: "review switches to build", skill: "review", startMode: config.ExecutionModePlan, wantMode: config.ExecutionModeBuild, wantSwitch: true},
		{name: "custom skill switches to build", skill: "custom", startMode: config.ExecutionModePlan, wantMode: config.ExecutionModeBuild, wantSwitch: true},
		{name: "security-audit preserves plan", skill: "security-audit", startMode: config.ExecutionModePlan, wantMode: config.ExecutionModePlan},
		{name: "security-audit preserves build", skill: "security-audit", startMode: config.ExecutionModeBuild, wantMode: config.ExecutionModeBuild},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var modes []string
			cfg := guardTestConfig()
			cfg.Modes.Default = tc.startMode
			runner := &recordingRunner{}
			loader := &fakeSkillLoader{skills: map[string]skill.Skill{
				tc.skill: {Name: tc.skill, Content: "BODY"},
			}}
			s := testNewSession(t, Dependencies{
				Runner:      runner,
				SkillNames:  []string{tc.skill},
				SkillLoader: loader,
				Config:      cfg,
				BaseEvents: output.SinkFunc(func(event output.Event) {
					payload, ok := event.Payload.(output.ModeChangedEvent)
					if !ok {
						return
					}
					mu.Lock()
					modes = append(modes, payload.Mode)
					mu.Unlock()
				}),
			})

			if err := s.InvokeSkill(context.Background(), SkillInvocation{Name: tc.skill}); err != nil {
				t.Fatalf("InvokeSkill: %v", err)
			}
			waitSettled(t, s)

			if got := s.Mode(); got != tc.wantMode {
				t.Fatalf("Mode() = %q, want %q", got, tc.wantMode)
			}
			mu.Lock()
			gotModes := slices.Clone(modes)
			mu.Unlock()
			if tc.wantSwitch {
				if want := []string{string(tc.wantMode)}; !slices.Equal(gotModes, want) {
					t.Fatalf("mode events = %v, want %v", gotModes, want)
				}
				return
			}
			if len(gotModes) != 0 {
				t.Fatalf("mode events = %v, want none for %q", gotModes, tc.skill)
			}
		})
	}
}

func TestInvokeSkillSubmitsImagesAndSubmissionID(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var userInputs []output.UserInputEvent
	runner := &recordingRunner{}
	cfg := guardTestConfig()
	cfg.Modes.Default = config.ExecutionModeBuild
	s := testNewSession(t, Dependencies{
		Runner:     runner,
		SkillNames: []string{"review"},
		Config:     cfg,
		BaseEvents: output.SinkFunc(func(event output.Event) {
			payload, ok := event.Payload.(output.UserInputEvent)
			if !ok {
				return
			}
			mu.Lock()
			userInputs = append(userInputs, payload)
			mu.Unlock()
		}),
	})
	images := []agent.ImageBlock{{MediaType: "image/png", Data: "aW1n"}}

	if err := s.InvokeSkill(context.Background(), SkillInvocation{
		Name:         "review",
		Args:         "check [img-1]",
		SubmissionID: "skill-sub-1",
		Images:       images,
	}); err != nil {
		t.Fatalf("InvokeSkill: %v", err)
	}
	waitSettled(t, s)

	if len(runner.convos) == 0 {
		t.Fatal("runner received no conversation")
	}
	msg := lastUserMessage(t, runner.convos[len(runner.convos)-1])
	wantContent := prompt.ModeNotice(config.ExecutionModeBuild) + "\n\n/review check [img-1]"
	if msg.Content != wantContent {
		t.Fatalf("submitted content = %q, want the literal slash text after the mode notice %q", msg.Content, wantContent)
	}
	if !reflect.DeepEqual(msg.Images, images) {
		t.Fatalf("submitted images = %+v, want %+v", msg.Images, images)
	}
	mu.Lock()
	gotInputs := slices.Clone(userInputs)
	mu.Unlock()
	if len(gotInputs) != 1 || gotInputs[0].SubmissionID != "skill-sub-1" {
		t.Fatalf("user input acknowledgements = %+v, want one with the invocation ID", gotInputs)
	}
}

func TestInvokeSkillQueuedWarningWhenEnableFailsButSubmitSucceeds(t *testing.T) {
	t.Parallel()
	loadErr := errors.New("skill body unreadable")
	loader := &fakeSkillLoader{errs: map[string]error{"review": loadErr}}
	runner := &recordingRunner{}
	cfg := guardTestConfig()
	cfg.Modes.Default = config.ExecutionModePlan
	s := testNewSession(t, Dependencies{
		Runner:      runner,
		SkillNames:  []string{"review"},
		SkillLoader: loader,
		Config:      cfg,
	})

	err := s.InvokeSkill(context.Background(), SkillInvocation{Name: "review", Args: "fix it"})
	if err == nil {
		t.Fatal("InvokeSkill = nil, want queued warning for the failed enable")
	}
	var queued *SkillInvocationQueuedError
	if !errors.As(err, &queued) {
		t.Fatalf("error = %v (%T), want *SkillInvocationQueuedError", err, err)
	}
	if !errors.Is(err, loadErr) {
		t.Fatalf("error = %v, want to wrap the load cause", err)
	}
	if got, want := err.Error(), "skill invocation queued with warnings: load skill review: skill body unreadable"; got != want {
		t.Fatalf("error text = %q, want %q", got, want)
	}
	waitSettled(t, s)
	if got, want := s.Mode(), config.ExecutionModeBuild; got != want {
		t.Fatalf("Mode() = %q, want %q after the queued invocation", got, want)
	}
	if got := runner.lastUserContent(t); !strings.Contains(got, "/review fix it") {
		t.Fatalf("submitted content = %q, want the literal slash text", got)
	}
}

func TestClassifySkillInvocationErrors(t *testing.T) {
	t.Parallel()
	enableWarn := errors.New("load skill review: missing")
	modeWarn := errors.New("switch mode refused")
	submitErr := errors.New("submit prompt refused")
	tests := []struct {
		name       string
		warnings   []error
		submitErr  error
		wantNil    bool
		wantQueued bool
		wantErrs   []error
		wantText   string
	}{
		{
			name:    "full success",
			wantNil: true,
		},
		{
			name:       "warnings with accepted submit",
			warnings:   []error{enableWarn, modeWarn},
			wantQueued: true,
			wantErrs:   []error{enableWarn, modeWarn},
			wantText:   "skill invocation queued with warnings: load skill review: missing\nswitch mode refused",
		},
		{
			name:      "warning joined with submit error",
			warnings:  []error{enableWarn},
			submitErr: submitErr,
			wantErrs:  []error{enableWarn, submitErr},
			wantText:  "load skill review: missing\nsubmit prompt refused",
		},
		{
			name:      "submit error only",
			submitErr: submitErr,
			wantErrs:  []error{submitErr},
			wantText:  "submit prompt refused",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := classifySkillInvocationErrors(tc.warnings, tc.submitErr)
			if tc.wantNil {
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatal("error = nil, want non-nil")
			}
			var queued *SkillInvocationQueuedError
			if got := errors.As(err, &queued); got != tc.wantQueued {
				t.Fatalf("errors.As(*SkillInvocationQueuedError) = %v, want %v (error %v)", got, tc.wantQueued, err)
			}
			if tc.wantQueued && queued.Unwrap() == nil {
				t.Fatal("queued error Unwrap = nil, want the joined warnings")
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Errorf("error = %v, want to match %v", err, want)
				}
			}
			if got := err.Error(); got != tc.wantText {
				t.Errorf("error text = %q, want %q", got, tc.wantText)
			}
		})
	}
}

func TestSkillInvocationQueuedErrorWithoutCause(t *testing.T) {
	t.Parallel()
	err := &SkillInvocationQueuedError{}
	if got, want := err.Error(), "skill invocation queued with warnings"; got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
	if err.Unwrap() != nil {
		t.Fatalf("Unwrap() = %v, want nil", err.Unwrap())
	}
}

func lastUserMessage(t *testing.T, conv []agent.Message) agent.Message {
	t.Helper()
	for i := len(conv) - 1; i >= 0; i-- {
		if conv[i].Role == agent.MessageRoleUser {
			return conv[i]
		}
	}
	t.Fatal("no user message in last conversation")
	return agent.Message{}
}
