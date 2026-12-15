package interactive

import (
	"context"
	"errors"
	"fmt"

	"github.com/luispabon/steiner/internal/config"
)

// WorkflowHandoffLaunch describes the workflow to start after an accepted
// handoff settles. ModelAlias is an optional proposed model to activate before
// launch, Submission is an optional literal prompt that takes precedence over
// invoking the Next skill with Args Target, and SubmissionID correlates the
// launched prompt with a host submission.
type WorkflowHandoffLaunch struct {
	Next         string
	Target       string
	Submission   string
	ModelAlias   string
	SubmissionID string
}

// WorkflowHandoffStage identifies the settlement stage that failed.
type WorkflowHandoffStage string

const (
	// WorkflowHandoffStageWait covers waiting for the accepted run and the
	// cancellation checks that run before the conversation is cleared.
	WorkflowHandoffStageWait WorkflowHandoffStage = "wait"
	// WorkflowHandoffStageValidate covers the driver/phase guard and proposed
	// model validation that run before the conversation is cleared.
	WorkflowHandoffStageValidate WorkflowHandoffStage = "validate"
	// WorkflowHandoffStageClear covers clearing the conversation.
	WorkflowHandoffStageClear WorkflowHandoffStage = "clear"
	// WorkflowHandoffStageSwitchModel covers switching to the proposed model
	// after the conversation was cleared.
	WorkflowHandoffStageSwitchModel WorkflowHandoffStage = "switch_model"
	// WorkflowHandoffStageLaunch covers starting the next workflow prompt,
	// including a cancellation observed after the conversation was cleared.
	WorkflowHandoffStageLaunch WorkflowHandoffStage = "launch"
)

// WorkflowHandoffError reports the settlement stage that failed and which
// earlier stages changed the session. Cleared reports that the conversation was
// replaced; ModelSwitched reports that the proposed model became active. Err
// is unwrapped for errors.Is and errors.As.
type WorkflowHandoffError struct {
	Stage         WorkflowHandoffStage
	Cleared       bool
	ModelSwitched bool
	Err           error
}

// Error implements error.
func (e *WorkflowHandoffError) Error() string {
	if e.Err == nil {
		return fmt.Sprintf("workflow handoff %s failed", e.Stage)
	}
	return fmt.Sprintf("workflow handoff %s: %v", e.Stage, e.Err)
}

// Unwrap returns the underlying stage error.
func (e *WorkflowHandoffError) Unwrap() error {
	return e.Err
}

// SettleWorkflowHandoff waits for the session's runs and driver to settle,
// validates the proposed model, clears the conversation, switches to the
// proposed model when it differs from the active model, and launches the next
// workflow. A non-empty Submission is submitted literally through SubmitPrompt
// with SubmissionID; otherwise InvokeSkill runs Next with Args Target. A
// failure returns *WorkflowHandoffError carrying the failed Stage and the
// stages that already succeeded, preserving errors.Is for the underlying
// cause.
func (s *Session) SettleWorkflowHandoff(ctx context.Context, launch WorkflowHandoffLaunch) error {
	if !s.WaitRuns(ctx) {
		err := ctx.Err()
		if err == nil {
			err = errors.New("run waiter refused to settle")
		}
		return &WorkflowHandoffError{Stage: WorkflowHandoffStageWait, Err: err}
	}
	if err := ctx.Err(); err != nil {
		return &WorkflowHandoffError{Stage: WorkflowHandoffStageWait, Err: err}
	}
	current := s.CurrentModelAlias()
	switchModel := launch.ModelAlias != "" && launch.ModelAlias != current
	if err := s.validateWorkflowHandoffBeforeClear(launch, switchModel); err != nil {
		return &WorkflowHandoffError{Stage: WorkflowHandoffStageValidate, Err: err}
	}
	if err := ctx.Err(); err != nil {
		return &WorkflowHandoffError{Stage: WorkflowHandoffStageWait, Err: err}
	}
	if err := s.Handle(ctx, ClearConversation{}); err != nil {
		return &WorkflowHandoffError{Stage: WorkflowHandoffStageClear, Err: err}
	}
	if switchModel {
		if err := s.Handle(ctx, SwitchModel{Name: launch.ModelAlias}); err != nil {
			return &WorkflowHandoffError{
				Stage:   WorkflowHandoffStageSwitchModel,
				Cleared: true,
				Err:     fmt.Errorf("conversation was cleared, but switching to model %q failed: %w", launch.ModelAlias, err),
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return &WorkflowHandoffError{
			Stage:         WorkflowHandoffStageLaunch,
			Cleared:       true,
			ModelSwitched: switchModel,
			Err:           err,
		}
	}
	var err error
	if launch.Submission != "" {
		err = s.Handle(ctx, SubmitPrompt{Text: launch.Submission, SubmissionID: launch.SubmissionID})
	} else {
		err = s.InvokeSkill(ctx, SkillInvocation{Name: launch.Next, Args: launch.Target, SubmissionID: launch.SubmissionID})
	}
	if err != nil {
		return &WorkflowHandoffError{
			Stage:         WorkflowHandoffStageLaunch,
			Cleared:       true,
			ModelSwitched: switchModel,
			Err:           err,
		}
	}
	return nil
}

// validateWorkflowHandoffBeforeClear refuses a handoff while a oneshot phase
// owns control or the live driver is busy, then validates a different proposed
// model before any conversation state is replaced.
func (s *Session) validateWorkflowHandoffBeforeClear(launch WorkflowHandoffLaunch, switchModel bool) error {
	s.mu.RLock()
	phaseActive := s.phase != nil
	driverBusy := s.driverBusyLocked()
	s.mu.RUnlock()
	if phaseActive {
		return errors.New("cannot hand off while oneshot is active")
	}
	if driverBusy {
		return errRunInProgress
	}
	if !switchModel {
		return nil
	}
	cfg := s.Config()
	if _, _, err := config.ParseModelReference(&cfg, launch.ModelAlias); err != nil {
		return fmt.Errorf("invalid selected handoff model %q: %w", launch.ModelAlias, err)
	}
	return nil
}
