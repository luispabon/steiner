package delegation

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tool"
)

func TestFollowUpWorktreeNote(t *testing.T) {
	t.Parallel()
	const original = "continue the review"
	known := func(fp worktreeFingerprint) worktreeFromBaseline {
		return worktreeFromBaseline{state: worktreeFromEndKnown, fp: fp}
	}
	tests := []struct {
		name   string
		source string
		prior  worktreeFromBaseline
		now    worktreeFingerprint
		want   string
	}{
		{
			name:   "no prior run",
			source: "src",
			now:    worktreeFingerprint{Head: "abcdef1234567890"},
			want:   original,
		},
		{
			name:   "unknown prior state",
			source: "src",
			prior:  worktreeFromBaseline{state: worktreeFromEndUnknown},
			now:    worktreeFingerprint{Head: "abcdef1234567890"},
			want:   "Note: src's worktree state after your last run is unknown. Re-check against the current tree.\n\n" + original,
		},
		{
			name:   "unchanged tree",
			source: "src",
			prior:  known(worktreeFingerprint{Head: "abcdef1234567890", Files: map[string]string{"a.txt": "sha256:one", "big.bin": worktreeFingerprintUnhashed}}),
			now:    worktreeFingerprint{Head: "abcdef1234567890", Files: map[string]string{"a.txt": "sha256:one", "big.bin": worktreeFingerprintUnhashed}},
			want:   original,
		},
		{
			name:   "head moved only",
			source: "src",
			prior:  known(worktreeFingerprint{Head: "abcdef1234567890", Files: map[string]string{"a.txt": "sha256:one"}}),
			now:    worktreeFingerprint{Head: "1234567890abcdef", Files: map[string]string{"a.txt": "sha256:one"}},
			want:   "Note: src's worktree changed since your last run (HEAD abcdef1 -> 1234567). Re-check against the current tree.\n\n" + original,
		},
		{
			name:   "short head values",
			source: "src",
			prior:  known(worktreeFingerprint{Head: "abc"}),
			now:    worktreeFingerprint{Head: "def"},
			want:   "Note: src's worktree changed since your last run (HEAD abc -> def). Re-check against the current tree.\n\n" + original,
		},
		{
			name:   "dirty only path cap",
			source: "src",
			prior:  known(worktreeFingerprint{Head: "abcdef1234567890", Files: map[string]string{}}),
			now: worktreeFingerprint{Head: "abcdef1234567890", Files: map[string]string{
				"g.txt": "sha256:g", "a.txt": "sha256:a", "c.txt": "sha256:c",
				"b.txt": "sha256:b", "f.txt": "sha256:f", "d.txt": "sha256:d", "e.txt": "sha256:e",
			}},
			want: "Note: src's worktree changed since your last run (changed: a.txt, b.txt, c.txt, d.txt, e.txt, +2 more). Re-check against the current tree.\n\n" + original,
		},
		{
			name:   "head and dirty",
			source: "src",
			prior:  known(worktreeFingerprint{Head: "abcdef1234567890", Files: map[string]string{"kept.txt": "sha256:one", "gone.txt": "sha256:one"}}),
			now:    worktreeFingerprint{Head: "fedcba9876543210", Files: map[string]string{"kept.txt": "sha256:two", "new.txt": "sha256:one"}},
			want:   "Note: src's worktree changed since your last run (HEAD abcdef1 -> fedcba9; changed: gone.txt, kept.txt, new.txt). Re-check against the current tree.\n\n" + original,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := followUpWorktreeNote(original, tt.source, tt.prior, tt.now); got != tt.want {
				t.Errorf("followUpWorktreeNote() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFollowUpPrepareBorrow(t *testing.T) {
	t.Parallel()
	const original = "continue the review"
	newBorrower := func(t *testing.T, h borrowedRunHarness, borrowed *BorrowedWorktree, prior *worktreeFingerprint) *ChildSession {
		t.Helper()
		session := &ChildSession{
			Spec:         Spec{AgentID: "borrower", AgentType: AgentTypeReview, WorktreeFrom: borrowed},
			Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial"}},
		}
		if !h.store.Save(session) {
			t.Fatal("failed to store the borrower session")
		}
		if prior != nil {
			h.store.SetWorktreeFromEnd("borrower", prior)
		}
		return session
	}

	t.Run("prefixes note for observed change", func(t *testing.T) {
		t.Parallel()
		h := newBorrowedRunHarness(t, &mockRunner{}, 1)
		prior, err := captureWorktreeFingerprintHost(context.Background(), h.want.Path, h.deps.HostGitOptions)
		if err != nil {
			t.Fatalf("capture prior fingerprint: %v", err)
		}
		if err := os.WriteFile(filepath.Join(h.want.Path, "changed.txt"), []byte("new\n"), 0o644); err != nil {
			t.Fatalf("write borrowed file: %v", err)
		}
		got, err := prepareFollowUpBorrow(context.Background(), h.deps.SubAgentHandlerDeps, newBorrower(t, h, h.want, &prior), original)
		if err != nil {
			t.Fatalf("prepareFollowUpBorrow() error = %v", err)
		}
		want := "Note: src's worktree changed since your last run (changed: changed.txt). Re-check against the current tree.\n\n" + original
		if got != want {
			t.Errorf("message = %q, want %q", got, want)
		}
	})

	t.Run("unchanged tree keeps original message", func(t *testing.T) {
		t.Parallel()
		h := newBorrowedRunHarness(t, &mockRunner{}, 1)
		current, err := captureWorktreeFingerprintHost(context.Background(), h.want.Path, h.deps.HostGitOptions)
		if err != nil {
			t.Fatalf("capture current fingerprint: %v", err)
		}
		got, err := prepareFollowUpBorrow(context.Background(), h.deps.SubAgentHandlerDeps, newBorrower(t, h, h.want, &current), original)
		if err != nil {
			t.Fatalf("prepareFollowUpBorrow() error = %v", err)
		}
		if got != original {
			t.Errorf("message = %q, want %q", got, original)
		}
	})

	t.Run("first run without a baseline keeps original message", func(t *testing.T) {
		t.Parallel()
		h := newBorrowedRunHarness(t, &mockRunner{}, 1)
		got, err := prepareFollowUpBorrow(context.Background(), h.deps.SubAgentHandlerDeps, newBorrower(t, h, h.want, nil), original)
		if err != nil {
			t.Fatalf("prepareFollowUpBorrow() error = %v", err)
		}
		if got != original {
			t.Errorf("message = %q, want %q with no prior borrowed run", got, original)
		}
	})

	t.Run("failed prior end read reports unknown state", func(t *testing.T) {
		t.Parallel()
		h := newBorrowedRunHarness(t, &mockRunner{}, 1)
		session := newBorrower(t, h, h.want, nil)
		h.store.SetWorktreeFromEnd(session.Spec.AgentID, nil)
		got, err := prepareFollowUpBorrow(context.Background(), h.deps.SubAgentHandlerDeps, session, original)
		if err != nil {
			t.Fatalf("prepareFollowUpBorrow() error = %v", err)
		}
		want := "Note: src's worktree state after your last run is unknown. Re-check against the current tree.\n\n" + original
		if got != want {
			t.Errorf("message = %q, want %q", got, want)
		}
	})

	t.Run("rejects changed stored binding", func(t *testing.T) {
		t.Parallel()
		h := newBorrowedRunHarness(t, &mockRunner{}, 1)
		other := plantWorktree(t, h.repo, "other")
		source, ok := h.store.Get("src")
		if !ok {
			t.Fatal("source session disappeared")
		}
		source.Remediation.WorktreePath = other.Path
		source.Remediation.ExpectedBranch = other.Branch
		got, err := prepareFollowUpBorrow(context.Background(), h.deps.SubAgentHandlerDeps, newBorrower(t, h, h.want, nil), original)
		if err == nil {
			t.Fatal("prepareFollowUpBorrow() accepted a changed borrowed path and branch")
		}
		if !tool.IsModelGuidance(err) {
			t.Errorf("error %v is not model guidance", err)
		}
		if !strings.Contains(err.Error(), "no longer matches the stored request") {
			t.Errorf("error = %q, want the stored-binding mismatch", err.Error())
		}
		if got != "" {
			t.Errorf("message = %q, want empty on failure", got)
		}
	})

	t.Run("fingerprint read failure is model guidance", func(t *testing.T) {
		t.Parallel()
		h := newBorrowedRunHarness(t, &mockRunner{}, 1)
		pointer, err := os.ReadFile(filepath.Join(h.want.Path, ".git"))
		if err != nil {
			t.Fatalf("read worktree git pointer: %v", err)
		}
		gitDir := strings.TrimSpace(strings.TrimPrefix(string(pointer), "gitdir:"))
		if err := os.WriteFile(filepath.Join(gitDir, "index"), []byte("not an index"), 0o644); err != nil {
			t.Fatalf("corrupt worktree index: %v", err)
		}
		got, err := prepareFollowUpBorrow(context.Background(), h.deps.SubAgentHandlerDeps, newBorrower(t, h, h.want, nil), original)
		if err == nil {
			t.Fatal("prepareFollowUpBorrow() succeeded with an unreadable borrowed worktree")
		}
		if !tool.IsModelGuidance(err) {
			t.Errorf("error %v is not model guidance", err)
		}
		if !strings.Contains(err.Error(), "follow_up: read src's borrowed worktree") || !strings.Contains(err.Error(), "capture worktree fingerprint") {
			t.Errorf("error = %q, want follow_up wrapper around the capture error", err.Error())
		}
		if got != "" {
			t.Errorf("message = %q, want empty on failure", got)
		}
	})
}

// borrowedRunRecorder records each child run request the real handlers
// dispatch, so a follow-up can be compared with the initial borrowed run.
type borrowedRunRecorder struct {
	mu       sync.Mutex
	requests []agent.RunRequest
}

func (r *borrowedRunRecorder) runner() *mockRunner {
	return &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		r.mu.Lock()
		r.requests = append(r.requests, req)
		r.mu.Unlock()
		if len(req.SourceConversation) == 0 {
			return successRunState(), nil
		}
		return agent.RunState{Conversation: req.SourceConversation, TurnCount: 2, StopReason: agent.StopReasonComplete}, nil
	}}
}

func (r *borrowedRunRecorder) all() []agent.RunRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]agent.RunRequest(nil), r.requests...)
}

func delegateBorrowedReview(ctx context.Context, t *testing.T, h borrowedRunHarness) Result {
	t.Helper()
	input := subAgentTask(AgentTypeReview, "review the borrowed tree")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(ctx, input)
	if err != nil {
		t.Fatalf("borrowed delegate error: %v", err)
	}
	exec, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("borrowed delegate result = %T, want tool.ExecutionResult", raw)
	}
	value, ok := exec.Value.(Result)
	if !ok {
		t.Fatalf("borrowed delegate value = %T, want Result", exec.Value)
	}
	return value
}

func callBorrowedFollowUp(ctx context.Context, t *testing.T, h borrowedRunHarness, agentID, message string) Result {
	t.Helper()
	raw, err := NewFollowUpHandler(h.deps.SubAgentHandlerDeps)(ctx, map[string]any{"agent_id": agentID, "message": message})
	if err != nil {
		t.Fatalf("follow_up(%q) error: %v", agentID, err)
	}
	exec, ok := raw.(tool.ExecutionResult)
	if !ok {
		t.Fatalf("follow_up result = %T, want tool.ExecutionResult", raw)
	}
	value, ok := exec.Value.(Result)
	if !ok {
		t.Fatalf("follow_up value = %T, want Result", exec.Value)
	}
	return value
}

func borrowedReportOf(t *testing.T, value Result) *agent.WorktreeFromReport {
	t.Helper()
	report := value.ProjectToolResult().WorktreeFrom
	if report == nil {
		t.Fatal("result envelope has no WorktreeFrom report")
	}
	return report
}

func lastSourceMessage(t *testing.T, req agent.RunRequest) agent.Message {
	t.Helper()
	if len(req.SourceConversation) == 0 {
		t.Fatal("run request has no source conversation")
	}
	last := req.SourceConversation[len(req.SourceConversation)-1]
	if last.Role != agent.MessageRoleUser {
		t.Fatalf("last source message role = %q, want user", last.Role)
	}
	return last
}

func saveBorrowedBorrower(t *testing.T, h borrowedRunHarness, id string) {
	t.Helper()
	h.store.Save(&ChildSession{
		Spec:         Spec{AgentID: id, AgentType: AgentTypeReview, Task: "review the borrowed tree", WorktreeFrom: h.want},
		Request:      agent.RunRequest{Prompt: promptWithConversation("initial task"), Limits: agent.Limits{MaxTurns: 2, MaxTokens: 9}},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial task"}, {Role: agent.MessageRoleAssistant, Content: "first answer"}},
		TurnCount:    1,
		TokenCount:   10,
	})
	// putOutputRecord keeps the seeded src record; seeding a ledger would
	// replace the scope's records.
	putOutputRecord(t, h.super, h.deps.GroupScope, agent.SubAgentOutput{
		AgentID: id, Status: string(StatusComplete), Origin: h.super.origin,
	})
}

// TestFollowUpWorktreeFromBorrowedLifecycle runs a real borrowed delegation,
// then a real follow_up on that borrower, and pins the root, the reported
// current revision, and the change note against the source tree between runs.
func TestFollowUpWorktreeFromBorrowedLifecycle(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		mutate    func(t *testing.T, dir string)
		wantDirty bool
		wantNote  func(before, after, message string) string
	}{
		{
			name:   "unchanged source note",
			mutate: func(*testing.T, string) {},
			wantNote: func(_, _, message string) string {
				return message
			},
		},
		{
			name: "commit and dirty edit note",
			mutate: func(t *testing.T, dir string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "committed.txt"), []byte("new\n"), 0o644); err != nil {
					t.Fatalf("write committed file: %v", err)
				}
				runCmd(t, dir, "git", "add", "committed.txt")
				runCmd(t, dir, "git", "commit", "-m", "advance source")
				if err := os.WriteFile(filepath.Join(dir, "dirty.txt"), []byte("edit\n"), 0o644); err != nil {
					t.Fatalf("write dirty file: %v", err)
				}
			},
			wantDirty: true,
			wantNote: func(before, after, message string) string {
				return fmt.Sprintf("Note: src's worktree changed since your last run (HEAD %s -> %s; changed: dirty.txt). Re-check against the current tree.\n\n%s",
					before[:7], after[:7], message)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := &borrowedRunRecorder{}
			h := newBorrowedRunHarness(t, rec.runner(), 2)
			borrowed := delegateBorrowedReview(batchCtx(testBatchID(1)), t, h)
			if _, ok := h.store.Get(borrowed.AgentID); !ok {
				t.Fatal("initial borrowed run did not save the borrower session")
			}
			if baseline := h.store.WorktreeFromEnd(borrowed.AgentID); baseline.state != worktreeFromEndKnown {
				t.Fatalf("initial borrowed run baseline = %+v, want a known end fingerprint", baseline)
			}
			before := testWorktreeHead(t, h.want.Path)
			tt.mutate(t, h.want.Path)
			after := testWorktreeHead(t, h.want.Path)

			const message = "continue the review"
			value := callBorrowedFollowUp(batchCtx(testBatchID(2)), t, h, borrowed.AgentID, message)
			if value.FollowUpCount != 1 {
				t.Errorf("FollowUpCount = %d, want 1", value.FollowUpCount)
			}
			reqs := rec.all()
			if len(reqs) != 2 {
				t.Fatalf("runner calls = %d, want an initial run and one follow_up", len(reqs))
			}
			for i, req := range reqs {
				if got := req.Prompt.ProjectRoot; got != h.want.Path {
					t.Errorf("run %d prompt project root = %q, want borrowed %q", i, got, h.want.Path)
				}
				if got := execWorkDirOf(t, req); got != h.want.Path {
					t.Errorf("run %d executor workdir = %q, want borrowed %q", i, got, h.want.Path)
				}
			}
			if got, want := lastSourceMessage(t, reqs[1]).Content, tt.wantNote(before, after, message); got != want {
				t.Errorf("follow_up message = %q, want %q", got, want)
			}
			record, ok := recordFor(t, h.super, h.deps.GroupScope, borrowed.AgentID)
			if !ok || len(record.Runs) == 0 {
				t.Fatalf("delivered follow_up left no output record runs: %+v, %v", record, ok)
			}
			if latest := record.Runs[len(record.Runs)-1]; latest.Message != message {
				t.Errorf("follow_up run record message = %q, want the exact caller message %q", latest.Message, message)
			}
			report := borrowedReportOf(t, value)
			if report.AgentID != "src" || report.Path != providerRelativeWorktreePath(h.repo, h.want.Path) {
				t.Errorf("report identity = (%q, %q), want src at project-relative path", report.AgentID, report.Path)
			}
			if report.Revision != after {
				t.Errorf("Revision = %q, want current HEAD %q", report.Revision, after)
			}
			if report.Dirty != tt.wantDirty || report.TreeChanged || report.EndRevision != "" || len(report.ChangedPaths) != 0 || report.ChangedPathsOmitted != 0 {
				t.Errorf("report = %+v, want revision %q, dirty %v and no tree change during the follow_up", report, after, tt.wantDirty)
			}
		})
	}
}

func TestFollowUpWorktreeFromPlanModeResumesBorrowedRoot(t *testing.T) {
	t.Parallel()
	rec := &borrowedRunRecorder{}
	h := newBorrowedRunHarness(t, rec.runner(), 2)
	planCtx := func(batch string) context.Context {
		return agent.WithToolBatchID(context.WithValue(context.Background(), tool.ExecutionModeKey{}, config.ExecutionModePlan), batch)
	}
	borrowed := delegateBorrowedReview(planCtx(testBatchID(1)), t, h)
	value := callBorrowedFollowUp(planCtx(testBatchID(2)), t, h, borrowed.AgentID, "re-check the borrowed tree")
	reqs := rec.all()
	if len(reqs) != 2 {
		t.Fatalf("runner calls = %d, want 2", len(reqs))
	}
	followReq := reqs[1]
	if followReq.Prompt.ProjectRoot != h.want.Path || execWorkDirOf(t, followReq) != h.want.Path {
		t.Errorf("plan-mode follow_up roots = (%q, %q), want borrowed %q", followReq.Prompt.ProjectRoot, execWorkDirOf(t, followReq), h.want.Path)
	}
	if got := lastSourceMessage(t, followReq).Content; got != "re-check the borrowed tree" {
		t.Errorf("plan-mode follow_up message = %q, want the unchanged message", got)
	}
	report := borrowedReportOf(t, value)
	if head := testWorktreeHead(t, h.want.Path); report.Revision != head || report.Dirty || report.TreeChanged {
		t.Errorf("report = %+v, want unchanged revision %q", report, head)
	}
}

func TestFollowUpWorktreeFromRejectedSources(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		arrange func(t *testing.T, h borrowedRunHarness)
		want    []string
		wantErr error
	}{
		{
			name: "pending source",
			arrange: func(t *testing.T, h borrowedRunHarness) {
				child := newBorrowSourceJob("src")
				child.job.GroupScope = h.deps.GroupScope
				spawnAsync(context.Background(), t, h.super, child)
				<-child.started
				t.Cleanup(func() { h.super.CancelAgent("src", false, CancelCauseUser) })
			},
			want: []string{"src", "still running, queued, or has a result you have not received"},
		},
		{
			name:    "tombstoned source",
			arrange: func(_ *testing.T, h borrowedRunHarness) { h.store.Invalidate("src") },
			want:    []string{"src", "no live session", "invalidated"},
		},
		{
			name: "removed source worktree",
			arrange: func(t *testing.T, h borrowedRunHarness) {
				if err := os.RemoveAll(h.want.Path); err != nil {
					t.Fatalf("remove source worktree: %v", err)
				}
			},
			want:    []string{"src", "no longer usable"},
			wantErr: os.ErrNotExist,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var ran atomic.Bool
			runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
				ran.Store(true)
				return successRunState(), nil
			}}
			h := newBorrowedRunHarness(t, runner, 2)
			const borrowerID = "borrower"
			saveBorrowedBorrower(t, h, borrowerID)
			tt.arrange(t, h)
			_, err := NewFollowUpHandler(h.deps.SubAgentHandlerDeps)(batchCtx(testBatchID(2)), map[string]any{
				"agent_id": borrowerID,
				"message":  "continue the review",
			})
			if err == nil {
				t.Fatal("follow_up succeeded against an unusable borrowed source")
			}
			if !tool.IsModelGuidance(err) {
				t.Errorf("rejection %v is not model guidance", err)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err.Error(), want)
				}
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("error %v does not wrap %v", err, tt.wantErr)
			}
			if ran.Load() {
				t.Error("runner ran for a rejected follow_up")
			}
			if session, ok := h.store.Get(borrowerID); !ok || session.FollowUpCount != 0 {
				t.Errorf("borrower session = %+v, want an unchanged zero follow-up count", session)
			}
		})
	}
}

// TestFollowUpWorktreeFromBorrowerHoldsLeaseAgainstSource pins the enqueue
// lease through real handler dispatch: while a borrowed follow_up runs, a
// follow_up on its source is denied until the borrower finishes. The running
// borrower also holds the shared worktree-use lock, which a CLI prune checks.
func TestFollowUpWorktreeFromBorrowerHoldsLeaseAgainstSource(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	followUpStarted := make(chan struct{})
	releaseFollowUp := make(chan struct{})
	runner := &mockRunner{runFunc: func(ctx context.Context, req agent.RunRequest) (agent.RunState, error) {
		if calls.Add(1) == 2 {
			close(followUpStarted)
			select {
			case <-releaseFollowUp:
			case <-ctx.Done():
				return agent.RunState{}, ctx.Err()
			}
		}
		if len(req.SourceConversation) == 0 {
			return successRunState(), nil
		}
		return agent.RunState{Conversation: req.SourceConversation, TurnCount: 2, StopReason: agent.StopReasonComplete}, nil
	}}
	h := newBorrowedRunHarness(t, runner, 2)
	borrowed := delegateBorrowedReview(batchCtx(testBatchID(1)), t, h)

	done := make(chan error, 1)
	go func() {
		_, err := NewFollowUpHandler(h.deps.SubAgentHandlerDeps)(batchCtx(testBatchID(2)), map[string]any{
			"agent_id": borrowed.AgentID,
			"message":  "second pass",
		})
		done <- err
	}()
	recv(t, followUpStarted, "borrower follow_up runner")

	_, err := NewFollowUpHandler(h.deps.SubAgentHandlerDeps)(batchCtx(testBatchID(3)), map[string]any{
		"agent_id": "src",
		"message":  "continue the source",
	})
	wantBlocked := fmt.Sprintf("src's worktree is in use by %s (worktree_from); wait for their results before continuing src", borrowed.AgentID)
	if err == nil || err.Error() != wantBlocked {
		t.Fatalf("source follow_up error = %v, want %q", err, wantBlocked)
	}
	if !tool.IsModelGuidance(err) {
		t.Error("source follow_up lease denial is not model guidance")
	}
	if state := jobFor(h.super, "src"); state != nil {
		t.Error("rejected source follow_up left a job in the supervisor")
	}

	close(releaseFollowUp)
	if err := recv(t, done, "borrower follow_up completion"); err != nil {
		t.Fatalf("borrower follow_up error: %v", err)
	}
	if _, err := NewFollowUpHandler(h.deps.SubAgentHandlerDeps)(batchCtx(testBatchID(4)), map[string]any{
		"agent_id": "src",
		"message":  "continue the source",
	}); err != nil {
		t.Fatalf("source follow_up after the borrower finished: %v", err)
	}
}
