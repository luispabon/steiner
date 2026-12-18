package delegation

import (
	"fmt"
	"sort"
	"strings"

	"github.com/luispabon/steiner/internal/tool"
)

// worktreeLeaseHeld reports whether state still holds the worktree identity it
// owns or borrows. The lease is derived from the job phase, never refcounted:
// a job holds until it reaches phaseDone, whether or not its result has been
// delivered.
func worktreeLeaseHeld(state *jobState) bool {
	return state.phase != phaseDone
}

// borrowConflictLocked reports the first worktree_from conflict job has with
// the live jobs in s.jobs. It must run with Supervisor.mu held. A borrowed
// job's source scan checks the source agent's own state; the holder scan keys
// on job.AgentID, so inheritors of one source do not block each other while
// the source itself is blocked by its holders. A job's own state is skipped in
// both scans so a re-enqueue never conflicts with itself.
func (s *Supervisor) borrowConflictLocked(job ChildJob) error {
	if job.Borrowed != nil && job.Borrowed.SourceAgentID != "" {
		source := job.Borrowed.SourceAgentID
		if held, ok := s.jobs[source]; ok && held.job.AgentID != job.AgentID && worktreeLeaseHeld(held) {
			return tool.WithModelGuidance(fmt.Errorf("worktree_from: %s is running, queued, or has a result you have not received; wait for its result first", source))
		}
	}
	return s.borrowHoldersLocked(job.AgentID)
}

// borrowHoldersLocked rejects incoming when another live job already borrows
// the worktree the incoming job owns. Holders are reported in sorted ID order.
func (s *Supervisor) borrowHoldersLocked(jobID string) error {
	if jobID == "" {
		return nil
	}
	var holders []string
	for _, state := range s.jobs {
		if state.job.AgentID == jobID || !worktreeLeaseHeld(state) {
			continue
		}
		if holder := state.job.Borrowed; holder != nil && holder.SourceAgentID == jobID {
			holders = append(holders, state.job.AgentID)
		}
	}
	if len(holders) == 0 {
		return nil
	}
	sort.Strings(holders)
	return tool.WithModelGuidance(fmt.Errorf("%s's worktree is in use by %s (worktree_from); wait for their results before continuing %s", jobID, strings.Join(holders, ", "), jobID))
}

// protectedWorktreesLocked returns the paths ProtectedWorktrees reports: the
// unjoined worktrees Shutdown recorded plus the borrowed worktrees non-done
// jobs use. It must run with Supervisor.mu held. Every path is compared in
// canonical worktreeRoot form so an alias of one directory is listed once;
// recorded protected paths keep their original spelling.
func (s *Supervisor) protectedWorktreesLocked() []string {
	paths := make([]string, 0, len(s.protected))
	canonical := make([]string, 0, len(s.protected))
	seen := func(candidate string) bool {
		for _, existing := range canonical {
			if samePath(existing, candidate) {
				return true
			}
		}
		return false
	}
	for path := range s.protected {
		resolved := canonicalWorktreePath(path)
		if seen(resolved) {
			continue
		}
		paths = append(paths, path)
		canonical = append(canonical, resolved)
	}
	for _, state := range s.jobs {
		borrowed := state.job.Borrowed
		if borrowed == nil || borrowed.Path == "" || !worktreeLeaseHeld(state) {
			continue
		}
		resolved := canonicalWorktreePath(borrowed.Path)
		if seen(resolved) {
			continue
		}
		paths = append(paths, resolved)
		canonical = append(canonical, resolved)
	}
	sort.Strings(paths)
	return paths
}
