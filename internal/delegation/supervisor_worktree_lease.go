package delegation

import (
	"fmt"
	"runtime"
	"sort"
	"strings"

	"github.com/luispabon/steiner/internal/tool"
)

// borrowConflictLocked reports the first worktree_from conflict job has with
// the live jobs in s.jobs. It must run with Supervisor.mu held. A borrowed
// job's source scan checks the source agent's own state; the holder scan keys
// on job.AgentID, so inheritors of one source do not block each other while
// the source itself is blocked by its holders. A job's own state is skipped in
// both scans so a re-enqueue never conflicts with itself.
func (s *Supervisor) borrowConflictLocked(job ChildJob) error {
	if job.Borrowed != nil && job.Borrowed.SourceAgentID != "" {
		source := job.Borrowed.SourceAgentID
		if held, ok := s.jobs[source]; ok && held.job.AgentID != job.AgentID && held.phase.holdsWorktreeLease() {
			return tool.WithModelGuidance(fmt.Errorf("worktree_from: %s is running, queued, or has a result you have not received; wait for its result first", source))
		}
	}
	return s.borrowHoldersLocked(job)
}

// borrowHoldersLocked rejects incoming when another live job already borrows
// the worktree the incoming job owns. Only a UsesWorktree type owns a
// worktree, so an incoming job of any other type skips the scan. Holders are
// reported in sorted ID order.
func (s *Supervisor) borrowHoldersLocked(job ChildJob) error {
	if job.AgentID == "" || !UsesWorktree(job.AgentType) {
		return nil
	}
	var holders []string
	for _, state := range s.jobs {
		if state.job.AgentID == job.AgentID || !state.phase.holdsWorktreeLease() {
			continue
		}
		if holder := state.job.Borrowed; holder != nil && holder.SourceAgentID == job.AgentID {
			holders = append(holders, state.job.AgentID)
		}
	}
	if len(holders) == 0 {
		return nil
	}
	sort.Strings(holders)
	return tool.WithModelGuidance(fmt.Errorf("%s's worktree is in use by %s (worktree_from); wait for their results before continuing %s", job.AgentID, strings.Join(holders, ", "), job.AgentID))
}

// protectedWorktrees returns the paths ProtectedWorktrees reports: the
// unjoined worktrees Shutdown recorded plus the borrowed worktrees non-done
// jobs use. It snapshots both under Supervisor.mu and resolves paths with the
// lock released. Every path is compared in canonical worktreeRoot form so an
// alias of one directory is listed once; recorded protected paths keep their
// original spelling.
func (s *Supervisor) protectedWorktrees() []string {
	recorded, borrowed := s.protectedWorktreeCandidates()
	sort.Strings(recorded)
	sort.Strings(borrowed)
	paths := make([]string, 0, len(recorded)+len(borrowed))
	seen := make(map[string]struct{}, len(recorded)+len(borrowed))
	add := func(canonical, display string) {
		key := canonicalPathKey(canonical)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		paths = append(paths, display)
	}
	for _, path := range recorded {
		add(canonicalWorktreePath(path), path)
	}
	for _, path := range borrowed {
		canonical := canonicalWorktreePath(path)
		add(canonical, canonical)
	}
	sort.Strings(paths)
	return paths
}

// protectedWorktreeCandidates snapshots the recorded protected paths and the
// borrowed paths of jobs holding a lease under Supervisor.mu.
func (s *Supervisor) protectedWorktreeCandidates() (recorded, borrowed []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	recorded = make([]string, 0, len(s.protected))
	for path := range s.protected {
		recorded = append(recorded, path)
	}
	for _, state := range s.jobs {
		b := state.job.Borrowed
		if b == nil || b.Path == "" || !state.phase.holdsWorktreeLease() {
			continue
		}
		borrowed = append(borrowed, b.Path)
	}
	return recorded, borrowed
}

// canonicalPathKey keys path dedupe by canonical spelling, folding case on
// Windows like samePath.
func canonicalPathKey(canonical string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(canonical)
	}
	return canonical
}
