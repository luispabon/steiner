package interactive

import (
	"context"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/provider"
)

// Action is the interface for all interactive-mode user actions.
type Action interface {
	isInteractiveAction()
}

// Controller is the interface for handling interactive-mode user actions.
// Implementations process actions such as prompt submission, approvals,
// interrupts, and model switches.
type Controller interface {
	Handle(ctx context.Context, action Action) error
}

// SubmitPrompt represents a user submitting a new prompt during an interactive
// session.
type SubmitPrompt struct {
	Text   string
	Images []agent.ImageBlock
	// SubmissionID correlates a host-tracked submission with the events
	// acknowledging the prompt it consumed. Empty for untracked prompts.
	SubmissionID string
	// RetiredImageRecoveryIDs names lineage image recovery records this prompt
	// resubmits. The session retires them once it accepts the prompt.
	RetiredImageRecoveryIDs []string
}

func (SubmitPrompt) isInteractiveAction() {}

// NotifySteer tells the session that text was added to the steer queue, so the
// conversation driver delivers it even when no run is active. A steer never
// retires image recovery records: it may be taken back before delivery, and
// the persisted record is then the only copy left.
type NotifySteer struct{}

func (NotifySteer) isInteractiveAction() {}

// RecordPromptHistory records a prompt that bypassed SubmitPrompt (for example
// a steer message queued during an active run) in prompt history.
type RecordPromptHistory struct {
	Text string
}

func (RecordPromptHistory) isInteractiveAction() {}

// RequestContextReport represents a user request to view the current context
// report during an interactive session. An empty AgentID reports the
// orchestrator; a non-empty AgentID reports that sub-agent.
type RequestContextReport struct {
	AgentID string
}

func (RequestContextReport) isInteractiveAction() {}

// RequestConfigReport represents a user request to view the current
// configuration during an interactive session.
type RequestConfigReport struct{}

func (RequestConfigReport) isInteractiveAction() {}

// RequestHistoryRecall represents a user request to view the archived
// conversation history of the current session.
type RequestHistoryRecall struct{}

func (RequestHistoryRecall) isInteractiveAction() {}

// SubmitApproval represents a user decision on an outstanding approval
// request during an interactive session.
type SubmitApproval struct {
	Identity string
	Tool     string
	Mode     string
	Decision string
}

func (SubmitApproval) isInteractiveAction() {}

// SubmitWorkflowHandoff represents a user decision on an outstanding workflow
// handoff request during an interactive session.
type SubmitWorkflowHandoff struct {
	Decision string
}

func (SubmitWorkflowHandoff) isInteractiveAction() {}

// WorkflowHandoffModelSelection describes the model alias preselected for a
// pending workflow handoff along with a short label naming its source.
type WorkflowHandoffModelSelection struct {
	ModelAlias  string
	SourceLabel string
}

// WorkflowHandoffModelSelector resolves the preselected model for a workflow
// handoff destination without mutating the active session model.
type WorkflowHandoffModelSelector interface {
	WorkflowHandoffModelSelection(destination string) WorkflowHandoffModelSelection
}

// InterruptActiveRun represents a user request to interrupt the currently
// active model run during an interactive session.
type InterruptActiveRun struct{}

func (InterruptActiveRun) isInteractiveAction() {}

// CancelDelegate represents a user request to cancel one active delegate.
type CancelDelegate struct {
	AgentID string
	Discard bool
}

func (CancelDelegate) isInteractiveAction() {}

// CancelAllDelegates represents a user request to cancel all active delegates.
type CancelAllDelegates struct{}

func (CancelAllDelegates) isInteractiveAction() {}

// RequestExit represents a user request to exit the interactive session.
type RequestExit struct{}

func (RequestExit) isInteractiveAction() {}

// SetSkillEnabled represents a user request to enable or disable a skill
// during an interactive session.
type SetSkillEnabled struct {
	Name    string
	Enabled bool
}

func (SetSkillEnabled) isInteractiveAction() {}

// SwitchModel represents a user request to switch the active model during an
// interactive session. Reasoning is nil when the switch carries no reasoning
// selection, leaving any previously stored session override for Name
// untouched. A non-nil Reasoning sets the session's runtime reasoning
// override for Name to that value.
type SwitchModel struct {
	Name      string
	Reasoning *provider.ReasoningOverride
}

func (SwitchModel) isInteractiveAction() {}

// SwitchProfile represents a user request to switch future role assignments
// during an interactive session without changing the active orchestrator model.
type SwitchProfile struct {
	Name string
}

func (SwitchProfile) isInteractiveAction() {}

// ClearConversation represents a user request to clear the conversation
// history during an interactive session.
type ClearConversation struct{}

func (ClearConversation) isInteractiveAction() {}

// TriggerManualCompaction represents a user request to manually compact the
// conversation history during an interactive session.
type TriggerManualCompaction struct {
	// Steering guides this manual compaction; empty means use the default prompt.
	Steering string
	// Done, when non-nil, runs after the driver adopts the compaction result
	// and attempts to save it, or after rejection or drain. It may run on a
	// different goroutine for rejection or drain and must be bounded and
	// nonblocking. A refusal before driver admission does not call Done.
	Done func()
}

func (TriggerManualCompaction) isInteractiveAction() {}

// LoadSession represents a user request to load a previously saved session
// into the current interactive session, replacing the current conversation.
type LoadSession struct{ SessionID string }

func (LoadSession) isInteractiveAction() {}

type requestSessionPicker struct{}

func (requestSessionPicker) isInteractiveAction() {}

// RenameSession represents a user request to set the current session's title.
// The title is normalized the way a prompt-derived title is and saved at once.
type RenameSession struct{ Title string }

func (RenameSession) isInteractiveAction() {}

// RotateSession generates a new session ID and clears the session title,
// giving the next workflow a clean identity independent of the current session.
type RotateSession struct{}

func (RotateSession) isInteractiveAction() {}

// RotateSessionWithGroup generates a new session ID, clears the session title,
// and stamps the session with a supplied run group.
type RotateSessionWithGroup struct{ Group string }

func (RotateSessionWithGroup) isInteractiveAction() {}

// ForkSession forks the current live session, saving it first before forking.
type ForkSession struct{}

func (ForkSession) isInteractiveAction() {}

// ForkSavedSession forks a previously saved session by ID.
type ForkSavedSession struct{ SessionID string }

func (ForkSavedSession) isInteractiveAction() {}

// SwitchMode represents a user request to switch the execution mode during an
// interactive session.
type SwitchMode struct {
	Mode config.ExecutionMode
}

func (SwitchMode) isInteractiveAction() {}

// SwitchOrchestrationLevel represents a user request to switch the
// orchestration level during an interactive session.
type SwitchOrchestrationLevel struct {
	Level config.OrchestrationLevel
}

func (SwitchOrchestrationLevel) isInteractiveAction() {}
