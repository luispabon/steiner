package delegation

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/tool"
)

const (
	// worktreeFromReportPathLimit caps the paths carried in a run report and
	// named in its output warning.
	worktreeFromReportPathLimit = 20
	// worktreeFromEndCaptureTimeout bounds the end fingerprint read so a
	// cancelled child's produced Result still reports its end state.
	worktreeFromEndCaptureTimeout = 10 * time.Second
	// worktreeFromFollowUpNotePathLimit caps the changed paths named in the
	// follow-up advisory note.
	worktreeFromFollowUpNotePathLimit = 5
)

// BorrowedWorktree names another agent's worktree that a delegation uses
// instead of one it owns. Path is the absolute host path and Branch is the
// branch expected there; neither grants ownership of the worktree.
type BorrowedWorktree struct {
	// SourceAgentID is the agent that owns the worktree. It is the worktree's
	// identity: one worktree belongs to one owner.
	SourceAgentID string `json:"source_agent_id"`
	// Path is the absolute host path of the borrowed worktree.
	Path string `json:"path"`
	// Branch is the branch the borrowed worktree is expected to have checked out.
	Branch string `json:"branch"`
}

// worktreeFromEndState reports what a session records about the borrowed
// worktree's state after its last run.
type worktreeFromEndState uint8

const (
	// worktreeFromEndNone means no borrowed run has ended on the session, so
	// there is no previous state to compare against.
	worktreeFromEndNone worktreeFromEndState = iota
	// worktreeFromEndKnown means fp holds the captured end state.
	worktreeFromEndKnown
	// worktreeFromEndUnknown means the last run's end read failed, so the
	// worktree's state after that run is unknown.
	worktreeFromEndUnknown
)

// worktreeFromBaseline is the borrowed-worktree state a session records when
// its last borrowed run ends, so a follow-up can compare against it. The zero
// value is worktreeFromEndNone.
type worktreeFromBaseline struct {
	state worktreeFromEndState
	fp    worktreeFingerprint
}

// bootstrapRoot is the working root a specialized child bootstraps with: a
// worktree it owns, or one borrowed from another agent. A borrowed root never
// grants ownership of the worktree.
type bootstrapRoot struct {
	owned    CodeWorktree
	borrowed *BorrowedWorktree
}

// workDir returns the root a child of agentType runs under. A borrowed path
// roots only a type that may borrow; an owned path applies only to
// worktree-isolated types. Otherwise the parent workDir is kept.
func (r bootstrapRoot) workDir(agentType AgentType, parentWorkDir string) string {
	if r.borrowed != nil && acceptsWorktreeFrom(agentType) {
		return r.borrowed.Path
	}
	if UsesWorktree(agentType) && r.owned.Path != "" {
		return r.owned.Path
	}
	return parentWorkDir
}

// prepareFollowUpBorrow revalidates the source of a borrowed-worktree session
// before a follow-up dispatches, without retargeting the stored request. It
// captures the current worktree fingerprint and prefixes message with a bounded
// change note against the baseline from the previous run. That note
// describes this handler-time snapshot; the borrowed Execute remains the
// authority on the revision the resumed run actually saw.
func prepareFollowUpBorrow(ctx context.Context, deps SubAgentHandlerDeps, session *ChildSession, message string) (string, error) {
	borrowed := session.Spec.WorktreeFrom
	if borrowed == nil {
		return message, nil
	}
	resolved, err := validateBorrowSource(ctx, SpecializedToolDeps{SubAgentHandlerDeps: deps}, borrowed.SourceAgentID)
	if err != nil {
		return "", err
	}
	if resolved.Path != borrowed.Path || resolved.Branch != borrowed.Branch {
		return "", tool.WithModelGuidance(fmt.Errorf(
			"follow_up: agent %q's borrowed worktree no longer matches the stored request (stored %q on branch %q, current %q on branch %q); dispatch a fresh sub_agent instead of resuming this one",
			borrowed.SourceAgentID, borrowed.Path, borrowed.Branch, resolved.Path, resolved.Branch))
	}
	current, err := captureWorktreeFingerprintHost(ctx, borrowed.Path, deps.HostGitOptions)
	if err != nil {
		return "", tool.WithModelGuidance(fmt.Errorf(
			"follow_up: read %s's borrowed worktree at %q: %w; re-check the source worktree before resuming, or dispatch a fresh sub_agent",
			borrowed.SourceAgentID, borrowed.Path, err))
	}
	var prior worktreeFromBaseline
	if deps.SessionStore != nil {
		prior = deps.SessionStore.WorktreeFromEnd(session.Spec.AgentID)
	}
	return followUpWorktreeNote(message, borrowed.SourceAgentID, prior, current), nil
}

// followUpWorktreeNote prefixes message with a bounded note describing how the
// borrowed worktree changed since the previous run ended. A first run records
// no baseline and leaves message unchanged; a previous run whose end read
// failed prefixes a one-line unknown-state note; an unchanged tree adds none.
func followUpWorktreeNote(message, sourceID string, prior worktreeFromBaseline, current worktreeFingerprint) string {
	switch prior.state {
	case worktreeFromEndNone:
		return message
	case worktreeFromEndUnknown:
		note := fmt.Sprintf("Note: %s's worktree state after your last run is unknown. Re-check against the current tree.", sourceID)
		return note + "\n\n" + message
	}
	headMoved, changed := diffWorktreeFingerprints(prior.fp, current)
	if !headMoved && len(changed) == 0 {
		return message
	}
	var details []string
	if headMoved {
		details = append(details, fmt.Sprintf("HEAD %s -> %s", shortWorktreeSHA(prior.fp.Head), shortWorktreeSHA(current.Head)))
	}
	if len(changed) > 0 {
		shown := min(len(changed), worktreeFromFollowUpNotePathLimit)
		details = append(details, "changed: "+formatCappedPathList(changed[:shown], len(changed)-shown))
	}
	note := fmt.Sprintf("Note: %s's worktree changed since your last run (%s). Re-check against the current tree.", sourceID, strings.Join(details, "; "))
	return note + "\n\n" + message
}

// formatCappedPathList renders shown paths joined by commas and names how many
// further paths were omitted as ", +N more".
func formatCappedPathList(shown []string, omitted int) string {
	switch {
	case len(shown) == 0 && omitted == 0:
		return ""
	case len(shown) == 0:
		return fmt.Sprintf("+%d more", omitted)
	case omitted == 0:
		return strings.Join(shown, ", ")
	default:
		return fmt.Sprintf("%s, +%d more", strings.Join(shown, ", "), omitted)
	}
}

// shortWorktreeSHA renders up to seven characters of a revision, preserving a
// shorter value as-is.
func shortWorktreeSHA(sha string) string {
	if len(sha) <= 7 {
		return sha
	}
	return sha[:7]
}

// worktreeFromAgentTypes lists the agent types that may borrow another agent's
// worktree. Order is the order used in schema and error guidance.
var worktreeFromAgentTypes = []AgentType{
	AgentTypeExplore,
	AgentTypeEvaluate,
	AgentTypeReview,
	AgentTypeSanityCheck,
}

// acceptsWorktreeFrom reports whether agentType may run in a borrowed worktree.
func acceptsWorktreeFrom(agentType AgentType) bool {
	return slices.Contains(worktreeFromAgentTypes, agentType)
}

// worktreeFromTypeList renders the supported borrower types as a plain list.
func worktreeFromTypeList() string {
	names := make([]string, len(worktreeFromAgentTypes))
	for i, agentType := range worktreeFromAgentTypes {
		names[i] = string(agentType)
	}
	return strings.Join(names, ", ")
}

// worktreeFromAllowedTypesGuidance is the shared allowed-type guidance for
// worktree_from, derived from worktreeFromAgentTypes.
func worktreeFromAllowedTypesGuidance() string {
	return fmt.Sprintf("worktree_from is only supported for %s sub-agents; only a code or documentor agent whose result you received can lend its worktree", worktreeFromTypeList())
}

// worktreeFromTypeError returns the model guidance for an agent type that
// cannot borrow a worktree.
func worktreeFromTypeError(toolName string, agentType AgentType) error {
	return tool.WithModelGuidance(fmt.Errorf("%s: worktree_from is not supported for the %s sub-agent; %s", toolName, agentType, worktreeFromAllowedTypesGuidance()))
}
