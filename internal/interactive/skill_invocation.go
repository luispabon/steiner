package interactive

import (
	"context"
	"errors"
	"fmt"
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
// with its images. Enabling and mode failures are warnings once the submission
// succeeds: they are returned joined in *SkillInvocationQueuedError so callers
// treat the invocation as queued. When the submission fails, it is joined with
// any earlier error as a normal error. SubmitPrompt's Handle contract reports
// no refusal today, so a nil submit error does not prove prompt admission.
func (s *Session) InvokeSkill(ctx context.Context, in SkillInvocation) error {
	var warnings []error
	if err := s.enableSkillExclusive(ctx, in.Name); err != nil {
		warnings = append(warnings, err)
	}
	if mode, switchMode := SkillExecutionMode(in.Name); switchMode {
		if err := s.Handle(ctx, SwitchMode{Mode: mode}); err != nil {
			warnings = append(warnings, err)
		}
	}
	submitErr := s.Handle(ctx, SubmitPrompt{
		Text:                    in.Text(),
		Images:                  in.Images,
		SubmissionID:            in.SubmissionID,
		RetiredImageRecoveryIDs: in.RetiredImageRecoveryIDs,
	})
	return classifySkillInvocationErrors(warnings, submitErr)
}

// classifySkillInvocationErrors treats warnings as accepted-invocation queued
// warnings only when the submission succeeded; a submit error joins them as an
// ordinary error.
func classifySkillInvocationErrors(warnings []error, submitErr error) error {
	if submitErr != nil {
		return errors.Join(append(warnings, submitErr)...)
	}
	joined := errors.Join(warnings...)
	if joined == nil {
		return nil
	}
	return &SkillInvocationQueuedError{Err: joined}
}

// SkillInvocationQueuedError reports preparatory warnings from an explicit
// skill invocation whose prompt was accepted for submission. Callers treat the
// invocation as queued, not refused; Err is the joined warnings and is
// unwrapped for errors.Is and errors.As.
type SkillInvocationQueuedError struct {
	Err error
}

// Error implements error.
func (e *SkillInvocationQueuedError) Error() string {
	if e.Err == nil {
		return "skill invocation queued with warnings"
	}
	return fmt.Sprintf("skill invocation queued with warnings: %v", e.Err)
}

// Unwrap returns the joined warning error.
func (e *SkillInvocationQueuedError) Unwrap() error {
	return e.Err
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
