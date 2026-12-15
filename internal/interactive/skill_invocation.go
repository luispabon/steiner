package interactive

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
)

// SkillInvocation is a direct `/skillname [args]` invocation: the skill to
// enable, its optional argument text, and the prompt submission it produces.
// SubmissionID optionally correlates the submitted prompt with a host
// submission.
type SkillInvocation struct {
	Name                    string
	Args                    string
	SubmissionID            string
	Images                  []agent.ImageBlock
	RetiredImageRecoveryIDs []string
}

// Text renders the literal `/skillname [args]` prompt text an invocation
// submits so the model sees an unambiguous invocation.
func (in SkillInvocation) Text() string {
	text := "/" + in.Name
	if in.Args != "" {
		text += " " + in.Args
	}
	return text
}

// ParseSkillInvocation matches text against a direct invocation of one of
// skillNames, returning the skill name and its trimmed arguments. Only an
// exact `/skillname` or `/skillname ...` line matches, so `/planning` never
// invokes `/plan`. Callers keep their own built-in command precedence.
func ParseSkillInvocation(text string, skillNames []string) (name, args string, ok bool) {
	trimmed := strings.TrimSpace(text)
	for _, skillName := range skillNames {
		command := "/" + skillName
		switch {
		case trimmed == command:
			return skillName, "", true
		case strings.HasPrefix(trimmed, command+" "):
			return skillName, strings.TrimSpace(strings.TrimPrefix(trimmed, command)), true
		}
	}
	return "", "", false
}

// SkillExecutionMode returns the execution mode a direct `/skillname`
// invocation switches the session into, and whether a switch is needed. The
// plan skill is the only plan-only workflow; every other skill (implement,
// review, simplify, pull-request, and any project/user-defined skill) implies
// normal workspace editing, so it maps to build mode. The security-audit skill
// reports on the current state rather than editing, so it preserves the mode
// the session is already in and requests no switch.
func SkillExecutionMode(skillName string) (config.ExecutionMode, bool) {
	switch skillName {
	case "plan":
		return config.ExecutionModePlan, true
	case "security-audit":
		return "", false
	}
	return config.ExecutionModeBuild, true
}

// InvokeSkill enables the named skill exclusively, switches the session into
// the skill's execution mode, and submits the invocation's literal slash text
// with its images. Enabling and mode failures are joined and returned after
// the submission, matching the interactive TUI's behaviour of sending the
// prompt regardless.
func (s *Session) InvokeSkill(ctx context.Context, in SkillInvocation) error {
	var errs []error
	if err := s.enableSkillExclusive(ctx, in.Name); err != nil {
		errs = append(errs, err)
	}
	if mode, switchMode := SkillExecutionMode(in.Name); switchMode {
		if err := s.Handle(ctx, SwitchMode{Mode: mode}); err != nil {
			errs = append(errs, err)
		}
	}
	if err := s.Handle(ctx, SubmitPrompt{
		Text:                    in.Text(),
		Images:                  in.Images,
		SubmissionID:            in.SubmissionID,
		RetiredImageRecoveryIDs: in.RetiredImageRecoveryIDs,
	}); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// enableSkillExclusive mirrors the TUI's direct-invocation skill selection:
// every other enabled skill is disabled before the named one is enabled.
func (s *Session) enableSkillExclusive(ctx context.Context, name string) error {
	enabled := s.skills.Snapshot()
	var errs []error
	for _, other := range enabled {
		if other == name {
			continue
		}
		if err := s.Handle(ctx, SetSkillEnabled{Name: other, Enabled: false}); err != nil {
			errs = append(errs, err)
		}
	}
	if !slices.Contains(enabled, name) {
		if err := s.Handle(ctx, SetSkillEnabled{Name: name, Enabled: true}); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
