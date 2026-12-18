package delegation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/tool"
)

func newBorrowTestSession(agentType AgentType, remediation *RemediationConfig) *ChildSession {
	return &ChildSession{
		Spec:         Spec{AgentID: "src", AgentType: agentType, Task: "source task"},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial"}},
		Remediation:  remediation,
	}
}

func borrowTestDeps(store *SessionStore, s *Supervisor, scope string) SpecializedToolDeps {
	return SpecializedToolDeps{SubAgentHandlerDeps: SubAgentHandlerDeps{
		SessionStore: store,
		Supervisor:   s,
		GroupScope:   scope,
	}}
}

func newBorrowSourceJob(id string) *asyncChild {
	child := newAsyncChild(id, "")
	child.job.AgentType = AgentTypeCode
	return child
}

func TestWorktreeFromAgentTypes(t *testing.T) {
	t.Parallel()
	want := []AgentType{AgentTypeExplore, AgentTypeEvaluate, AgentTypeReview, AgentTypeSanityCheck}
	if !reflect.DeepEqual(worktreeFromAgentTypes, want) {
		t.Fatalf("worktreeFromAgentTypes = %v, want %v", worktreeFromAgentTypes, want)
	}
	for _, agentType := range AllAgentTypes() {
		wantAccepts := slicesContainsAgentType(want, agentType)
		if got := acceptsWorktreeFrom(agentType); got != wantAccepts {
			t.Errorf("acceptsWorktreeFrom(%q) = %v, want %v", agentType, got, wantAccepts)
		}
	}
}

func slicesContainsAgentType(types []AgentType, want AgentType) bool {
	for _, agentType := range types {
		if agentType == want {
			return true
		}
	}
	return false
}

func TestParseWorktreeFrom(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   map[string]any
		want    string
		wantErr bool
	}{
		{name: "omitted", input: map[string]any{}},
		{name: "null", input: map[string]any{"worktree_from": nil}},
		{name: "trimmed", input: map[string]any{"worktree_from": "  child-1\t"}, want: "child-1"},
		{name: "empty", input: map[string]any{"worktree_from": ""}, wantErr: true},
		{name: "whitespace", input: map[string]any{"worktree_from": " \t "}, wantErr: true},
		{name: "number", input: map[string]any{"worktree_from": 7}, wantErr: true},
		{name: "array", input: map[string]any{"worktree_from": []any{"child-1"}}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseWorktreeFrom(SubAgentToolName, tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				wantErr := "sub_agent: worktree_from must be a sub-agent ID string"
				if err.Error() != wantErr {
					t.Errorf("error = %q, want %q", err.Error(), wantErr)
				}
				if !tool.IsModelGuidance(err) {
					t.Error("worktree_from shape error is not model guidance")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Errorf("parseWorktreeFrom() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResolveWorktreeFromRejectsUnsupportedBorrowerTypes(t *testing.T) {
	t.Parallel()
	for _, agentType := range []AgentType{AgentTypeCode, AgentTypeDocumentor, AgentTypeResearch, AgentTypeVision} {
		t.Run(string(agentType), func(t *testing.T) {
			_, err := resolveWorktreeFrom(context.Background(), SpecializedToolDeps{}, agentType, map[string]any{"worktree_from": "src"})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tool.IsModelGuidance(err) {
				t.Error("unsupported buyer error is not model guidance")
			}
			for _, want := range []string{
				SubAgentToolName + ":",
				"not supported for the " + string(agentType) + " sub-agent",
				"explore, evaluate, review, sanity_check",
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err.Error(), want)
				}
			}
		})
	}
}

func TestValidateBorrowSourceRejectsPendingSource(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		arrange func(t *testing.T, s *Supervisor, scope, sourceID string)
	}{
		{
			name: "running",
			arrange: func(t *testing.T, s *Supervisor, scope, sourceID string) {
				child := newBorrowSourceJob(sourceID)
				child.job.GroupScope = scope
				spawnAsync(context.Background(), t, s, child)
				<-child.started
			},
		},
		{
			name: "queued",
			arrange: func(t *testing.T, s *Supervisor, scope, sourceID string) {
				blocker := newBorrowSourceJob("blocker")
				blocker.job.GroupScope = scope
				spawnAsync(context.Background(), t, s, blocker)
				<-blocker.started
				child := newBorrowSourceJob(sourceID)
				child.job.GroupScope = scope
				spawnAsync(context.Background(), t, s, child)
			},
		},
		{
			name: "undelivered result",
			arrange: func(t *testing.T, s *Supervisor, scope, sourceID string) {
				child := newBorrowSourceJob(sourceID)
				child.job.GroupScope = scope
				spawnAsync(context.Background(), t, s, child)
				<-child.started
				close(child.release)
				waitFinished(t, s, sourceID)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, _ := newAsyncSupervisor(1)
			scope := openTestScope(t, s)
			t.Cleanup(func() { _ = s.Shutdown(context.Background(), CancelCauseSystem) })
			store := NewSessionStore()
			store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: "/wt/src", ExpectedBranch: "delegate/src"}))
			tt.arrange(t, s, scope, "src")
			_, err := validateBorrowSource(context.Background(), borrowTestDeps(store, s, scope), "src")
			if err == nil {
				t.Fatal("expected pending-source error, got nil")
			}
			if !tool.IsModelGuidance(err) {
				t.Error("pending-source error is not model guidance")
			}
			for _, want := range []string{"src", "still running, queued, or has a result you have not received"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err.Error(), want)
				}
			}
		})
	}
}

func TestValidateBorrowSourceRejectsInvalidSources(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		arrange func(t *testing.T) (SpecializedToolDeps, string)
		want    []string
		wantErr error
	}{
		{
			name: "empty group scope",
			arrange: func(_ *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: "/wt/src", ExpectedBranch: "delegate/src"}))
				return borrowTestDeps(store, s, ""), "src"
			},
			want: []string{"src", "not an agent in this conversation"},
		},
		{
			name: "nil supervisor",
			arrange: func(_ *testing.T) (SpecializedToolDeps, string) {
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: "/wt/src", ExpectedBranch: "delegate/src"}))
				return borrowTestDeps(store, nil, "scope"), "src"
			},
			want: []string{"src", "not an agent in this conversation"},
		},
		{
			name: "unknown agent",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				return borrowTestDeps(NewSessionStore(), s, openTestScope(t, s)), "ghost"
			},
			want: []string{"ghost", "not an agent in this conversation"},
		},
		{
			name: "cross-scope agent",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				other := openTestScope(t, s)
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: "/wt/src", ExpectedBranch: "delegate/src"}))
				seedOwnedFollowUpOutput(t, s, other, "src")
				return borrowTestDeps(store, s, scope), "src"
			},
			want: []string{"src", "not an agent in this conversation"},
		},
		{
			name: "tombstoned source",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: "/wt/src", ExpectedBranch: "delegate/src"}))
				seedOwnedFollowUpOutput(t, s, scope, "src")
				store.Invalidate("src")
				return borrowTestDeps(store, s, scope), "src"
			},
			want: []string{"src", "no live session", "invalidated"},
		},
		{
			name: "source without session",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				seedOwnedFollowUpOutput(t, s, scope, "src")
				return borrowTestDeps(NewSessionStore(), s, scope), "src"
			},
			want: []string{"src", "no live session"},
		},
		{
			name: "non-worktree source type",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeResearch, nil))
				seedOwnedFollowUpOutput(t, s, scope, "src")
				return borrowTestDeps(store, s, scope), "src"
			},
			want: []string{"src", "is a research sub-agent", "only code or documentor sub-agents own a worktree"},
		},
		{
			name: "source with nil remediation",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeCode, nil))
				seedOwnedFollowUpOutput(t, s, scope, "src")
				return borrowTestDeps(store, s, scope), "src"
			},
			want: []string{"src", "no owned worktree"},
		},
		{
			name: "source with empty worktree path",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeDocumentor, &RemediationConfig{WorktreePath: "   ", ExpectedBranch: "delegate/src"}))
				seedOwnedFollowUpOutput(t, s, scope, "src")
				return borrowTestDeps(store, s, scope), "src"
			},
			want: []string{"src", "no owned worktree"},
		},
		{
			name: "source with empty expected branch",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: "/wt/src", ExpectedBranch: "  "}))
				seedOwnedFollowUpOutput(t, s, scope, "src")
				return borrowTestDeps(store, s, scope), "src"
			},
			want: []string{"src", "no expected branch", "matches its branch"},
		},
		{
			name: "missing worktree",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				store := NewSessionStore()
				missing := filepath.Join(t.TempDir(), "gone")
				store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: missing, ExpectedBranch: "delegate/gone"}))
				seedOwnedFollowUpOutput(t, s, scope, "src")
				return borrowTestDeps(store, s, scope), "src"
			},
			want:    []string{"src", "delegate/gone", "no longer usable"},
			wantErr: os.ErrNotExist,
		},
		{
			name: "worktree on wrong branch",
			arrange: func(t *testing.T) (SpecializedToolDeps, string) {
				repo := setupTestRepo(t)
				wt := plantWorktree(t, repo, "src")
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				store := NewSessionStore()
				store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: wt.Path, ExpectedBranch: "delegate/wrong"}))
				seedOwnedFollowUpOutput(t, s, scope, "src")
				return borrowTestDeps(store, s, scope), "src"
			},
			want: []string{"src", "delegate/wrong", "no longer usable", "verify worktree branch"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps, sourceID := tt.arrange(t)
			got, err := validateBorrowSource(context.Background(), deps, sourceID)
			if err == nil {
				t.Fatalf("validateBorrowSource() = %+v, want error", got)
			}
			if got != nil {
				t.Errorf("validateBorrowSource() result = %+v, want nil", got)
			}
			if !tool.IsModelGuidance(err) {
				t.Error("validation error is not model guidance")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q missing %q", err.Error(), want)
				}
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("error %v does not wrap %v", err, tt.wantErr)
			}
		})
	}
}

func TestValidateBorrowSourceAcceptsDeliveredWorktreeSources(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	wt := plantWorktree(t, repo, "src")
	aliasPath := wt.Path + string(os.PathSeparator) + "."
	for _, sourceType := range []AgentType{AgentTypeCode, AgentTypeDocumentor} {
		for _, borrower := range worktreeFromAgentTypes {
			t.Run(string(sourceType)+" source for "+string(borrower), func(t *testing.T) {
				s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
				scope := openTestScope(t, s)
				store := NewSessionStore()
				store.Save(newBorrowTestSession(sourceType, &RemediationConfig{WorktreePath: aliasPath, ExpectedBranch: wt.Branch}))
				seedOwnedFollowUpOutput(t, s, scope, "src")
				got, err := resolveWorktreeFrom(context.Background(), borrowTestDeps(store, s, scope), borrower, map[string]any{"worktree_from": "src"})
				if err != nil {
					t.Fatalf("resolveWorktreeFrom() error = %v", err)
				}
				want := &BorrowedWorktree{SourceAgentID: "src", Path: wt.Path, Branch: wt.Branch}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("resolveWorktreeFrom() = %+v, want %+v", got, want)
				}
				if got.Path != canonicalWorktreePath(aliasPath) {
					t.Errorf("borrowed path = %q, want canonical %q", got.Path, canonicalWorktreePath(aliasPath))
				}
			})
		}
	}
}

func TestValidateBorrowSourceAcceptsAnyDeliveredFinalStatus(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	wt := plantWorktree(t, repo, "src")
	for _, status := range []Status{StatusComplete, StatusPartial, StatusFailed, StatusCancelled} {
		t.Run(string(status), func(t *testing.T) {
			s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
			scope := openTestScope(t, s)
			store := NewSessionStore()
			store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: wt.Path, ExpectedBranch: wt.Branch}))
			seedFollowUpOutput(t, s, scope, agent.SubAgentOutput{
				AgentID: "src", AgentType: string(AgentTypeCode), Status: string(status), Output: "result", Origin: s.origin,
			})
			got, err := validateBorrowSource(context.Background(), borrowTestDeps(store, s, scope), "src")
			if err != nil {
				t.Fatalf("validateBorrowSource() error = %v for delivered %s result", err, status)
			}
			if got == nil || got.SourceAgentID != "src" {
				t.Fatalf("validateBorrowSource() = %+v, want borrowed src", got)
			}
		})
	}
}

// borrowedRunHarness bundles the fixtures shared by borrowed-worktree run tests:
// a planted source worktree with a delivered session, a supervisor and scope,
// and specialized deps rooted at the source repo.
type borrowedRunHarness struct {
	deps   SpecializedToolDeps
	store  *SessionStore
	super  *Supervisor
	repo   string
	source CodeWorktree
	want   *BorrowedWorktree
}

func newBorrowedRunHarness(t *testing.T, runner AgentRunner, maxParallel int) borrowedRunHarness {
	t.Helper()
	repo := setupTestRepo(t)
	source := plantWorktree(t, repo, "src")
	controller := NewActiveController()
	s := NewSupervisor(SupervisorOptions{MaxParallel: maxParallel, Controller: controller})
	scope := openTestScope(t, s)
	t.Cleanup(func() { _ = s.Shutdown(context.Background(), CancelCauseSystem) })
	store := NewSessionStore()
	store.Save(newBorrowTestSession(AgentTypeCode, &RemediationConfig{WorktreePath: source.Path, ExpectedBranch: source.Branch}))
	seedOwnedFollowUpOutput(t, s, scope, "src")
	deps := minimalDeps(runner)
	deps.WorkDir = repo
	deps.SessionStore = store
	deps.Supervisor = s
	deps.ActiveController = controller
	deps.GroupScope = scope
	return borrowedRunHarness{
		deps:   deps,
		store:  store,
		super:  s,
		repo:   repo,
		source: source,
		want:   &BorrowedWorktree{SourceAgentID: "src", Path: canonicalWorktreePath(source.Path), Branch: source.Branch},
	}
}

func execWorkDirOf(t *testing.T, req agent.RunRequest) string {
	t.Helper()
	scopedExec, ok := req.Executor.(scopedToolExecutor)
	if !ok {
		t.Fatalf("executor type = %T, want scopedToolExecutor", req.Executor)
	}
	inner, ok := scopedExec.inner.(*tool.Executor)
	if !ok {
		t.Fatalf("scoped executor inner type = %T, want *tool.Executor", scopedExec.inner)
	}
	return inner.WorkDir()
}

func retainedTracePath(t *testing.T, s *Supervisor, agentID string) string {
	t.Helper()
	traces := s.traceStore()
	traces.mu.Lock()
	defer traces.mu.Unlock()
	writer := traces.retained[agentID]
	if writer == nil {
		t.Fatalf("no retained trace writer for %q", agentID)
	}
	return writer.path
}

func assemblyContainsBlock(assembly prompt.Assembly, want string) bool {
	for _, block := range assembly.Blocks {
		if strings.Contains(block.Content, want) {
			return true
		}
	}
	return false
}

func ledgerEntryFor(t *testing.T, s *Supervisor, agentID string) agent.SubAgentLedgerEntry {
	t.Helper()
	for _, entry := range s.Ledger() {
		if entry.AgentID == agentID {
			return entry
		}
	}
	t.Fatalf("ledger has no entry for %q", agentID)
	return agent.SubAgentLedgerEntry{}
}

func assertIdentityOnlyWorktreeFrom(t *testing.T, report *agent.WorktreeFromReport, wantAgentID, wantPath string) {
	t.Helper()
	if report == nil {
		t.Fatal("WorktreeFrom report is nil")
	}
	if report.AgentID != wantAgentID || report.Path != wantPath {
		t.Errorf("WorktreeFrom identity = (%q, %q), want (%q, %q)", report.AgentID, report.Path, wantAgentID, wantPath)
	}
	if report.Revision != "" || report.Dirty || report.TreeChanged || report.EndRevision != "" || len(report.ChangedPaths) != 0 || report.ChangedPathsOmitted != 0 {
		t.Errorf("WorktreeFrom report = %+v, want identity only", report)
	}
	keys, data := marshalKeys(t, report)
	assertKeys(t, keys, data, []string{"agent_id", "path"}, []string{"revision", "dirty", "tree_changed", "end_revision", "changed_paths", "changed_paths_omitted"})
}

func TestSpecializedHandler_WorktreeFromRootsBorrowedRunAtSource(t *testing.T) {
	t.Parallel()
	for _, agentType := range worktreeFromAgentTypes {
		t.Run(string(agentType), func(t *testing.T) {
			t.Parallel()
			var captured agent.RunRequest
			runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
				captured = req
				return successRunState(), nil
			}}
			h := newBorrowedRunHarness(t, runner, 4)
			const marker = "borrowed-tree-project-context"
			if err := os.WriteFile(filepath.Join(h.want.Path, "PROJECT.md"), []byte(marker), 0o644); err != nil {
				t.Fatalf("write project context marker: %v", err)
			}
			h.deps.ProjectContextConfig = config.ProjectContextConfig{ExtraFiles: []string{"PROJECT.md"}}
			before, err := ListCodeWorktrees(context.Background(), h.repo)
			if err != nil {
				t.Fatalf("list worktrees before: %v", err)
			}

			input := subAgentTask(agentType, "inspect the borrowed tree")
			input["worktree_from"] = "src"
			raw, err := SubAgentToolDef(h.deps, nil).Handler(batchCtx(testBatchID(1)), input)
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			delegated, ok := raw.(tool.ExecutionResult).Value.(Result)
			if !ok {
				t.Fatalf("result value = %T, want Result", raw.(tool.ExecutionResult).Value)
			}
			if delegated.Status != StatusComplete {
				t.Fatalf("result status = %q, want %q", delegated.Status, StatusComplete)
			}
			if delegated.WorktreePath != "" || delegated.WorktreeBranch != "" {
				t.Errorf("result worktree = (%q, %q), want empty for a borrowed run", delegated.WorktreePath, delegated.WorktreeBranch)
			}
			session, ok := h.store.Get(delegated.AgentID)
			if !ok {
				t.Fatalf("child session %q not saved", delegated.AgentID)
			}
			if !reflect.DeepEqual(session.Spec.WorktreeFrom, h.want) {
				t.Errorf("stored Spec.WorktreeFrom = %+v, want %+v", session.Spec.WorktreeFrom, h.want)
			}
			if session.Remediation != nil {
				t.Errorf("stored Remediation = %+v, want nil for a borrowed run", session.Remediation)
			}
			if got := captured.Prompt.ProjectRoot; got != h.want.Path {
				t.Errorf("child prompt project root = %q, want borrowed %q", got, h.want.Path)
			}
			skipProject, _ := childContextSkips(agentType)
			if captured.Prompt.SkipProjectContext != skipProject {
				t.Errorf("SkipProjectContext = %v, want %v", captured.Prompt.SkipProjectContext, skipProject)
			}
			if got := execWorkDirOf(t, captured); got != h.want.Path {
				t.Errorf("child executor workdir = %q, want borrowed %q", got, h.want.Path)
			}
			assembly, err := prompt.Assemble(context.Background(), captured.Prompt)
			if err != nil {
				t.Fatalf("assemble prompt: %v", err)
			}
			if got := assemblyContainsBlock(assembly, marker); got == skipProject {
				t.Errorf("project context marker present = %v for %s, want %v", got, agentType, !skipProject)
			}
			tracePath := retainedTracePath(t, h.super, delegated.AgentID)
			if rel, err := filepath.Rel(h.repo, tracePath); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				t.Errorf("trace path = %q, want it under parent root %q", tracePath, h.repo)
			}
			after, err := ListCodeWorktrees(context.Background(), h.repo)
			if err != nil {
				t.Fatalf("list worktrees after: %v", err)
			}
			if len(after) != len(before) {
				t.Errorf("owned worktree count changed from %d to %d", len(before), len(after))
			}
		})
	}
}

func TestSpecializedHandler_WorktreeFromPlanModeRunsAtSource(t *testing.T) {
	t.Parallel()
	var captured agent.RunRequest
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		captured = req
		return successRunState(), nil
	}}
	h := newBorrowedRunHarness(t, runner, 4)
	ctx := agent.WithToolBatchID(context.WithValue(context.Background(), tool.ExecutionModeKey{}, config.ExecutionModePlan), testBatchID(1))
	input := subAgentTask(AgentTypeReview, "review the borrowed tree")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(ctx, input)
	if err != nil {
		t.Fatalf("plan-mode borrowed handler error: %v", err)
	}
	delegated := raw.(tool.ExecutionResult).Value.(Result)
	if delegated.WorktreePath != "" {
		t.Errorf("WorktreePath = %q, want empty in plan mode", delegated.WorktreePath)
	}
	if captured.Prompt.ProjectRoot != h.want.Path || execWorkDirOf(t, captured) != h.want.Path {
		t.Errorf("plan-mode borrowed roots = (%q, %q), want %q", captured.Prompt.ProjectRoot, execWorkDirOf(t, captured), h.want.Path)
	}
}

func TestSpecializedHandler_WorktreeFromAsyncRunNeverOwnsBorrowedPath(t *testing.T) {
	t.Parallel()
	started := make(chan agent.RunRequest, 1)
	release := make(chan struct{})
	runner := &mockRunner{runFunc: func(ctx context.Context, req agent.RunRequest) (agent.RunState, error) {
		started <- req
		select {
		case <-release:
			return successRunState(), nil
		case <-ctx.Done():
			return agent.RunState{}, ctx.Err()
		}
	}}
	h := newBorrowedRunHarness(t, runner, 4)
	sink := newChannelSink()
	h.super.SetCompletionSink(sink)
	h.deps.AsyncSubAgents = true

	input := subAgentTask(AgentTypeExplore, "inspect the borrowed tree asynchronously")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(batchCtx(testBatchID(1)), input)
	if err != nil {
		t.Fatalf("async borrowed handler error: %v", err)
	}
	ack, ok := raw.(tool.ExecutionResult).Value.(AckResult)
	if !ok {
		t.Fatalf("async result = %T, want AckResult", raw.(tool.ExecutionResult).Value)
	}
	req := recv(t, started, "borrowed child runner")
	if got := req.Prompt.ProjectRoot; got != h.want.Path {
		t.Errorf("async child prompt project root = %q, want borrowed %q", got, h.want.Path)
	}
	if got := execWorkDirOf(t, req); got != h.want.Path {
		t.Errorf("async child executor workdir = %q, want borrowed %q", got, h.want.Path)
	}

	h.super.mu.Lock()
	state := h.super.jobs[ack.AgentID]
	var childJobWorktree CodeWorktree
	if state != nil {
		childJobWorktree = state.job.Worktree
	}
	h.super.mu.Unlock()
	if state == nil {
		t.Fatalf("borrowed job %q not registered", ack.AgentID)
	}
	if childJobWorktree.Path != "" || childJobWorktree.Branch != "" {
		t.Errorf("ChildJob.Worktree = %+v, want zero for a borrowed run", childJobWorktree)
	}
	borrowed, ownedWorktree := stateBorrowedAndWorktree(t, h.super, ack.AgentID)
	if borrowed == nil || borrowed.SourceAgentID != "src" {
		t.Errorf("job.Borrowed = %+v, want source src", borrowed)
	}
	if ownedWorktree.Path != "" || ownedWorktree.Branch != "" {
		t.Errorf("state.worktree = %+v, want zero (Prepare must not return the borrowed path)", ownedWorktree)
	}
	registered, ok := h.deps.ActiveController.WorktreeFor(ack.AgentID)
	if !ok {
		t.Fatalf("borrowed child %q not registered in ActiveController", ack.AgentID)
	}
	if registered.Path != "" || registered.Branch != "" {
		t.Errorf("ActiveController worktree = %+v, want zero", registered)
	}
	if entry := ledgerEntryFor(t, h.super, ack.AgentID); entry.WorktreeFrom != "src" || entry.WorktreePath != "" {
		t.Errorf("ledger entry = %+v, want WorktreeFrom src and empty WorktreePath", entry)
	}

	close(release)
	batch := recv(t, sink.ch, "borrowed async completion")
	if len(batch) != 1 || batch[0].AgentID != ack.AgentID || batch[0].Status != string(StatusComplete) {
		t.Fatalf("completion = %+v, want complete for %s", batch, ack.AgentID)
	}
	if strings.Contains(batch[0].Body, "worktree_path") {
		t.Errorf("completion body claims an owned worktree_path: %s", batch[0].Body)
	}
}

func TestSpecializedHandler_WorktreeFromRemovedWhileQueuedFails(t *testing.T) {
	t.Parallel()
	var runCalled atomic.Bool
	runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		runCalled.Store(true)
		return successRunState(), nil
	}}
	h := newBorrowedRunHarness(t, runner, 1)
	sink := newChannelSink()
	h.super.SetCompletionSink(sink)
	h.deps.AsyncSubAgents = true

	blocker := newAsyncChild("blocker", "")
	spawnAsync(batchCtx(testBatchID(1)), t, h.super, blocker)
	<-blocker.started

	input := subAgentTask(AgentTypeSanityCheck, "check the borrowed tree")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(batchCtx(testBatchID(2)), input)
	if err != nil {
		t.Fatalf("async borrowed handler error: %v", err)
	}
	ack, ok := raw.(tool.ExecutionResult).Value.(AckResult)
	if !ok || !ack.Queued {
		t.Fatalf("ack = %+v, want queued borrow", raw.(tool.ExecutionResult).Value)
	}
	if err := os.RemoveAll(h.want.Path); err != nil {
		t.Fatalf("remove borrowed worktree: %v", err)
	}
	close(blocker.release)

	var completion agent.SubAgentCompletion
	for completion.AgentID != ack.AgentID {
		for _, c := range recv(t, sink.ch, "completion") {
			if c.AgentID == ack.AgentID {
				completion = c
			}
		}
	}
	if completion.Status != string(StatusFailed) {
		t.Fatalf("queued borrow completion status = %q, want failed", completion.Status)
	}
	var envelope agent.DelegationResultEnvelope
	if err := json.Unmarshal([]byte(completion.Body), &envelope); err != nil {
		t.Fatalf("unmarshal completion body %q: %v", completion.Body, err)
	}
	want := fmt.Sprintf("worktree %s no longer exists", h.want.Path)
	if !strings.Contains(envelope.Output, want) {
		t.Errorf("completion output = %q, want %q", envelope.Output, want)
	}
	traces := h.super.traceStore()
	traces.mu.Lock()
	_, active := traces.active[ack.AgentID]
	_, retained := traces.retained[ack.AgentID]
	traces.mu.Unlock()
	if active || retained {
		t.Errorf("trace writer for %s left registered (active=%v retained=%v)", ack.AgentID, active, retained)
	}
	if runCalled.Load() {
		t.Fatal("borrowed runner ran after the source worktree vanished while queued")
	}
}

func TestSpecializedHandler_WorktreeFromBlockingFailureIsExplicit(t *testing.T) {
	t.Parallel()
	var runCalled atomic.Bool
	runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		runCalled.Store(true)
		return successRunState(), nil
	}}
	h := newBorrowedRunHarness(t, runner, 1)
	blocker := newAsyncChild("blocker", "")
	spawnAsync(batchCtx(testBatchID(1)), t, h.super, blocker)
	<-blocker.started

	const childID = "borrowed-blocking"
	input := subAgentTask(AgentTypeReview, "review the borrowed tree")
	input["worktree_from"] = "src"
	done := make(chan error, 1)
	go func() {
		ctx := agent.WithDelegationAgentID(batchCtx(testBatchID(2)), childID)
		_, err := SubAgentToolDef(h.deps, nil).Handler(ctx, input)
		done <- err
	}()
	waitUntil(t, func() bool { return h.super.IsPending(childID) })
	if err := os.RemoveAll(h.want.Path); err != nil {
		t.Fatalf("remove borrowed worktree: %v", err)
	}
	close(blocker.release)

	err := recv(t, done, "blocking borrowed handler")
	if err == nil {
		t.Fatal("blocking borrowed run succeeded after its worktree vanished")
	}
	wantPrefix := fmt.Sprintf("worktree %s no longer exists", h.want.Path)
	if !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("error = %q, want prefix %q", err.Error(), wantPrefix)
	}
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("error %v does not wrap os.ErrNotExist", err)
	}
	if runCalled.Load() {
		t.Fatal("borrowed runner ran with a vanished worktree")
	}
}

func TestSpecializedHandler_WorktreeFromCancelWithDiscardPreservesSource(t *testing.T) {
	t.Parallel()
	started := make(chan struct{})
	runner := &mockRunner{runFunc: func(ctx context.Context, _ agent.RunRequest) (agent.RunState, error) {
		close(started)
		<-ctx.Done()
		return agent.RunState{}, ctx.Err()
	}}
	h := newBorrowedRunHarness(t, runner, 4)
	sink := newChannelSink()
	h.super.SetCompletionSink(sink)
	h.deps.AsyncSubAgents = true

	input := subAgentTask(AgentTypeEvaluate, "evaluate the borrowed tree")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(batchCtx(testBatchID(1)), input)
	if err != nil {
		t.Fatalf("async borrowed handler error: %v", err)
	}
	ack, ok := raw.(tool.ExecutionResult).Value.(AckResult)
	if !ok {
		t.Fatalf("async result = %T, want AckResult", raw.(tool.ExecutionResult).Value)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("borrowed runner did not start")
	}
	if outcome := h.super.CancelAgent(ack.AgentID, true, CancelCauseUser); outcome != CancelAccepted {
		t.Fatalf("CancelAgent with discard = %v, want CancelAccepted", outcome)
	}
	batch := recv(t, sink.ch, "cancelled borrowed completion")
	if len(batch) != 1 || batch[0].AgentID != ack.AgentID || batch[0].Status != string(StatusCancelled) {
		t.Fatalf("completion = %+v, want cancelled for %s", batch, ack.AgentID)
	}
	if err := verifyCodeWorktreeHost(context.Background(), h.source.Path, h.source.Branch, HostGitOptions{}); err != nil {
		t.Fatalf("source worktree changed by borrower discard: %v", err)
	}
	if _, ok := h.store.Get("src"); !ok {
		t.Fatal("borrower discard invalidated the source session")
	}
	if entry := ledgerEntryFor(t, h.super, ack.AgentID); entry.WorktreeFrom != "src" || entry.WorktreePath != "" {
		t.Errorf("ledger entry = %+v, want WorktreeFrom src and empty WorktreePath", entry)
	}
	after, err := ListCodeWorktrees(context.Background(), h.repo)
	if err != nil {
		t.Fatalf("list worktrees after discard: %v", err)
	}
	if len(after) != 1 {
		t.Errorf("owned worktree count = %d, want only the source worktree", len(after))
	}
}

func TestSuperviseDelegateWrapsBorrowedExecuteBeforeInner(t *testing.T) {
	t.Parallel()
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	missing := filepath.Join(t.TempDir(), "gone")
	if err := os.MkdirAll(missing, 0o755); err != nil {
		t.Fatalf("create unregistered borrowed worktree: %v", err)
	}
	borrowed := &BorrowedWorktree{SourceAgentID: "src", Path: missing, Branch: "delegate/src"}
	var innerCalled atomic.Bool
	_, err := superviseDelegate(context.Background(), SubAgentHandlerDeps{Supervisor: s}, Spec{
		AgentID:      "borrower",
		AgentType:    AgentTypeExplore,
		WorktreeFrom: borrowed,
	}, "", CodeWorktree{}, nil, func(context.Context) (tool.ExecutionResult, error) {
		innerCalled.Store(true)
		return tool.ExecutionResult{}, nil
	}, func() tool.ExecutionResult { return tool.ExecutionResult{} }, nil)
	if err == nil {
		t.Fatal("superviseDelegate succeeded with a missing borrowed worktree")
	}
	wantPrefix := "worktree_from: src's worktree is missing or no longer on branch delegate/src: "
	if !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("error = %q, want prefix %q", err.Error(), wantPrefix)
	}
	if innerCalled.Load() {
		t.Fatal("borrowed Execute inner ran after verification failed")
	}
}

func TestWrapBorrowedExecutePreCanceledDelegatesToInner(t *testing.T) {
	t.Parallel()
	parentDir := t.TempDir()
	const wantPath = ".steiner/worktrees/p/b/src"
	missing := filepath.Join(parentDir, ".steiner", "worktrees", "p", "b", "src")
	borrowed := &BorrowedWorktree{SourceAgentID: "src", Path: missing, Branch: "delegate/src"}
	events := &recordingEventSink{}
	deps := SpecializedToolDeps{SubAgentHandlerDeps: SubAgentHandlerDeps{Events: events, WorkDir: parentDir}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	want := tool.ExecutionResult{Value: Result{AgentID: "borrower", Status: StatusCancelled}}
	called := false
	var innerErr error
	got, err := wrapBorrowedExecute(deps, Spec{
		AgentID:      "borrower",
		AgentType:    AgentTypeExplore,
		WorktreeFrom: borrowed,
	}, func(innerCtx context.Context) (tool.ExecutionResult, error) {
		called = true
		innerErr = innerCtx.Err()
		return want, nil
	})(ctx)
	if !called {
		t.Fatal("borrowed Execute inner was not reached with a pre-canceled context")
	}
	if !errors.Is(innerErr, context.Canceled) {
		t.Errorf("inner context error = %v, want context.Canceled", innerErr)
	}
	if err != nil {
		t.Fatalf("pre-canceled borrowed Execute error = %v, want nil", err)
	}
	gotResult, ok := got.Value.(Result)
	if !ok {
		t.Fatalf("result value = %T, want Result", got.Value)
	}
	assertIdentityOnlyWorktreeFrom(t, gotResult.worktreeFrom, "src", wantPath)
	// Compare everything else against the inner result unchanged.
	gotResult.worktreeFrom = nil
	got.Value = gotResult
	if !reflect.DeepEqual(got, want) {
		t.Errorf("result = %+v, want %+v", got, want)
	}
	for _, event := range events.Events() {
		if event.Type == evt.EventTypeDelegationFailed {
			t.Errorf("pre-canceled borrowed Execute emitted DelegationFailed: %+v", event)
		}
	}
}

func TestSpecializedHandler_WorktreeFromQueuedCancellationIsIdentityOnly(t *testing.T) {
	t.Parallel()
	var runCalled atomic.Bool
	runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		runCalled.Store(true)
		return successRunState(), nil
	}}
	h := newBorrowedRunHarness(t, runner, 1)
	sink := newChannelSink()
	h.super.SetCompletionSink(sink)
	h.deps.AsyncSubAgents = true

	blocker := newAsyncChild("blocker", "")
	spawnAsync(batchCtx(testBatchID(1)), t, h.super, blocker)
	<-blocker.started

	input := subAgentTask(AgentTypeReview, "review the borrowed tree while queued")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(batchCtx(testBatchID(2)), input)
	if err != nil {
		t.Fatalf("async borrowed handler error: %v", err)
	}
	ack, ok := raw.(tool.ExecutionResult).Value.(AckResult)
	if !ok || !ack.Queued {
		t.Fatalf("ack = %+v, want queued borrow", raw.(tool.ExecutionResult).Value)
	}
	if got := h.super.CancelAgent(ack.AgentID, false, CancelCauseUser); got != CancelAccepted {
		t.Fatalf("cancel queued borrow = %v, want CancelAccepted", got)
	}
	close(blocker.release)

	var completion agent.SubAgentCompletion
	for completion.AgentID != ack.AgentID {
		for _, c := range recv(t, sink.ch, "completion") {
			if c.AgentID == ack.AgentID {
				completion = c
			}
		}
	}
	if completion.Status != string(StatusCancelled) {
		t.Fatalf("queued borrow completion status = %q, want cancelled", completion.Status)
	}
	var envelope agent.DelegationResultEnvelope
	if err := json.Unmarshal([]byte(completion.Body), &envelope); err != nil {
		t.Fatalf("unmarshal completion body %q: %v", completion.Body, err)
	}
	assertIdentityOnlyWorktreeFrom(t, envelope.WorktreeFrom, "src", providerRelativeWorktreePath(h.repo, h.want.Path))
	if envelope.WorktreePath != "" {
		t.Errorf("completion worktree_path = %q, want empty for a borrowed run", envelope.WorktreePath)
	}
	if runCalled.Load() {
		t.Fatal("cancelled queued borrower ran the runner")
	}
}

func TestBuildWorktreeFromReport(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	borrowed := &BorrowedWorktree{
		SourceAgentID: "src",
		Path:          filepath.Join(root, ".steiner", "worktrees", "p", "b", "src"),
		Branch:        "delegate/src",
	}
	const wantPath = ".steiner/worktrees/p/b/src"
	start := worktreeFingerprint{
		Head:  "head-start",
		Files: map[string]string{"dirty.txt": "before"},
	}
	changedFiles := func(n int) worktreeFingerprint {
		files := map[string]string{"dirty.txt": "before"}
		for i := range n {
			files[fmt.Sprintf("file-%02d.txt", i)] = "new"
		}
		return worktreeFingerprint{Head: "head-start", Files: files}
	}

	tests := []struct {
		name        string
		start       worktreeFingerprint
		end         *worktreeFingerprint
		endErr      error
		wantDirty   bool
		wantChanged bool
		wantEndRev  string
		wantPaths   []string
		wantOmitted int
	}{
		{
			name:      "unchanged clean tree",
			start:     worktreeFingerprint{Head: "head-start"},
			end:       &worktreeFingerprint{Head: "head-start"},
			wantPaths: []string{},
		},
		{
			name:      "unchanged dirty tree",
			start:     start,
			end:       &worktreeFingerprint{Head: "head-start", Files: map[string]string{"dirty.txt": "before"}},
			wantDirty: true,
			wantPaths: []string{},
		},
		{
			name:        "capped diff keeps twenty sorted paths",
			start:       start,
			end:         func() *worktreeFingerprint { fp := changedFiles(25); return &fp }(),
			wantDirty:   true,
			wantChanged: true,
			wantPaths:   cappedSortedPaths(20),
			wantOmitted: 5,
		},
		{
			name:        "head moved reports end revision",
			start:       worktreeFingerprint{Head: "head-start"},
			end:         &worktreeFingerprint{Head: "head-end"},
			wantChanged: true,
			wantEndRev:  "head-end",
			wantPaths:   []string{},
		},
		{
			name:        "end read failure reports no paths",
			start:       start,
			endErr:      errors.New("git status failed"),
			wantDirty:   true,
			wantChanged: true,
			wantPaths:   []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			report := buildWorktreeFromReport(borrowed, root, tt.start, tt.end, tt.endErr)
			if report.AgentID != "src" || report.Path != wantPath {
				t.Errorf("identity = (%q, %q), want (src, %q)", report.AgentID, report.Path, wantPath)
			}
			if report.Revision != tt.start.Head {
				t.Errorf("Revision = %q, want %q", report.Revision, tt.start.Head)
			}
			if report.Dirty != tt.wantDirty {
				t.Errorf("Dirty = %v, want %v", report.Dirty, tt.wantDirty)
			}
			if report.TreeChanged != tt.wantChanged {
				t.Errorf("TreeChanged = %v, want %v", report.TreeChanged, tt.wantChanged)
			}
			if report.EndRevision != tt.wantEndRev {
				t.Errorf("EndRevision = %q, want %q", report.EndRevision, tt.wantEndRev)
			}
			if !slices.Equal(report.ChangedPaths, tt.wantPaths) {
				t.Errorf("ChangedPaths = %v, want %v", report.ChangedPaths, tt.wantPaths)
			}
			if report.ChangedPathsOmitted != tt.wantOmitted {
				t.Errorf("ChangedPathsOmitted = %d, want %d", report.ChangedPathsOmitted, tt.wantOmitted)
			}
		})
	}
}

func cappedSortedPaths(limit int) []string {
	paths := make([]string, 0, limit)
	for i := range limit {
		paths = append(paths, fmt.Sprintf("file-%02d.txt", i))
	}
	return paths
}

func TestWorktreeFromWarning(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		report        *agent.WorktreeFromReport
		endErr        error
		unhashedCount int
		want          string
	}{
		{
			name:   "unchanged",
			report: &agent.WorktreeFromReport{AgentID: "src", TreeChanged: false},
		},
		{
			name:   "changed path",
			report: &agent.WorktreeFromReport{AgentID: "src", TreeChanged: true, ChangedPaths: []string{"a.go"}},
			want:   "Warning: src's worktree differs between the start and end of this run (1 path: a.go). Inspect it before merging.",
		},
		{
			name:   "changed paths over report cap",
			report: &agent.WorktreeFromReport{AgentID: "src", TreeChanged: true, ChangedPaths: []string{"a.go"}, ChangedPathsOmitted: 4},
			want:   "Warning: src's worktree differs between the start and end of this run (5 paths: a.go, +4 more). Inspect it before merging.",
		},
		{
			name: "head moved only",
			report: &agent.WorktreeFromReport{
				AgentID:     "src",
				TreeChanged: true,
				Revision:    "head-start",
				EndRevision: "head-end",
			},
			want: "Warning: src's worktree differs between the start and end of this run (HEAD head-start to head-end). Inspect it before merging.",
		},
		{
			name: "head moved with changed path",
			report: &agent.WorktreeFromReport{
				AgentID:      "src",
				TreeChanged:  true,
				Revision:     "head-start",
				EndRevision:  "head-end",
				ChangedPaths: []string{"a.go"},
			},
			want: "Warning: src's worktree differs between the start and end of this run (1 path: a.go; HEAD head-start to head-end). Inspect it before merging.",
		},
		{
			name:          "no change but capped paths",
			report:        &agent.WorktreeFromReport{AgentID: "src", TreeChanged: false},
			unhashedCount: 3,
			want:          "Warning: 3 paths exceeded the hash cap; changes to their contents were not checked.",
		},
		{
			name:          "change with capped paths",
			report:        &agent.WorktreeFromReport{AgentID: "src", TreeChanged: true, ChangedPaths: []string{"a.go"}},
			unhashedCount: 2,
			want: "Warning: src's worktree differs between the start and end of this run (1 path: a.go). Inspect it before merging.\n" +
				"Warning: 2 paths exceeded the hash cap; changes to their contents were not checked.",
		},
		{
			name:   "end read failure",
			report: &agent.WorktreeFromReport{AgentID: "src", TreeChanged: true, ChangedPaths: []string{"a.go"}},
			endErr: errors.New("git status failed"),
			want:   "Warning: src's worktree could not be read at the end of this run: git status failed.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := worktreeFromWarning("src", tt.report, tt.endErr, tt.unhashedCount)
			if got != tt.want {
				t.Errorf("worktreeFromWarning() = %q, want %q", got, tt.want)
			}
		})
	}
}

func testWorktreeHead(t *testing.T, worktreePath string) string {
	t.Helper()
	return strings.TrimSpace(runCmdOutput(t, worktreePath, "git", "rev-parse", "HEAD"))
}

func TestSpecializedHandler_WorktreeFromBlockingReportsEdit(t *testing.T) {
	t.Parallel()
	runner := &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		if err := os.WriteFile(filepath.Join(req.Prompt.ProjectRoot, "borrower.txt"), []byte("edit\n"), 0o644); err != nil {
			return agent.RunState{}, fmt.Errorf("write borrowed file: %w", err)
		}
		return successRunState(), nil
	}}
	h := newBorrowedRunHarness(t, runner, 2)
	head := testWorktreeHead(t, h.want.Path)
	input := subAgentTask(AgentTypeReview, "review the borrowed tree")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(batchCtx(testBatchID(1)), input)
	if err != nil {
		t.Fatalf("blocking borrowed handler error: %v", err)
	}
	delegated := raw.(tool.ExecutionResult).Value.(Result)
	if delegated.WorktreePath != "" || delegated.providerWorktreePath != "" {
		t.Errorf("owned worktree = (%q, %q), want empty for a borrower", delegated.WorktreePath, delegated.providerWorktreePath)
	}
	for _, want := range []string{"Warning: src's worktree differs between the start and end of this run", "1 path: borrower.txt", "Inspect it before merging."} {
		if !strings.Contains(delegated.Output, want) {
			t.Errorf("result output %q missing %q", delegated.Output, want)
		}
	}
	if len(delegated.Warnings) != 0 {
		t.Errorf("Warnings = %v, want empty; the tree-change warning belongs in Output", delegated.Warnings)
	}
	envelope := delegated.ProjectToolResult()
	if envelope.WorktreePath != "" {
		t.Errorf("envelope WorktreePath = %q, want empty", envelope.WorktreePath)
	}
	report := envelope.WorktreeFrom
	if report == nil {
		t.Fatal("envelope WorktreeFrom is nil")
	}
	if report.AgentID != "src" || report.Path != providerRelativeWorktreePath(h.repo, h.want.Path) {
		t.Errorf("report identity = (%q, %q), want src at project-relative path", report.AgentID, report.Path)
	}
	if report.Revision != head {
		t.Errorf("Revision = %q, want %q", report.Revision, head)
	}
	if report.Dirty || !report.TreeChanged {
		t.Errorf("Dirty/TreeChanged = (%v, %v), want (false, true)", report.Dirty, report.TreeChanged)
	}
	if !slices.Equal(report.ChangedPaths, []string{"borrower.txt"}) {
		t.Errorf("ChangedPaths = %v, want [borrower.txt]", report.ChangedPaths)
	}
	if report.EndRevision != "" || report.ChangedPathsOmitted != 0 {
		t.Errorf("EndRevision/ChangedPathsOmitted = (%q, %d), want empty/zero", report.EndRevision, report.ChangedPathsOmitted)
	}
}

func TestSpecializedHandler_WorktreeFromBlockingReportsNoChange(t *testing.T) {
	t.Parallel()
	runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		return successRunState(), nil
	}}
	h := newBorrowedRunHarness(t, runner, 2)
	head := testWorktreeHead(t, h.want.Path)
	input := subAgentTask(AgentTypeExplore, "inspect the borrowed tree")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(batchCtx(testBatchID(1)), input)
	if err != nil {
		t.Fatalf("blocking borrowed handler error: %v", err)
	}
	delegated := raw.(tool.ExecutionResult).Value.(Result)
	if strings.Contains(delegated.Output, "Warning:") {
		t.Errorf("unchanged run output carries a warning: %q", delegated.Output)
	}
	report := delegated.ProjectToolResult().WorktreeFrom
	if report == nil {
		t.Fatal("envelope WorktreeFrom is nil")
	}
	if report.Revision != head {
		t.Errorf("Revision = %q, want %q", report.Revision, head)
	}
	if report.Dirty || report.TreeChanged || report.EndRevision != "" || len(report.ChangedPaths) != 0 {
		t.Errorf("unchanged report = %+v, want revision only", report)
	}
}

func TestSpecializedHandler_WorktreeFromAsyncAckIsIdentityOnly(t *testing.T) {
	t.Parallel()
	started := make(chan agent.RunRequest, 1)
	release := make(chan struct{})
	runner := &mockRunner{runFunc: func(ctx context.Context, req agent.RunRequest) (agent.RunState, error) {
		started <- req
		select {
		case <-release:
			return successRunState(), nil
		case <-ctx.Done():
			return agent.RunState{}, ctx.Err()
		}
	}}
	h := newBorrowedRunHarness(t, runner, 2)
	sink := newChannelSink()
	h.super.SetCompletionSink(sink)
	h.deps.AsyncSubAgents = true
	input := subAgentTask(AgentTypeExplore, "inspect the borrowed tree asynchronously")
	input["worktree_from"] = "src"
	raw, err := SubAgentToolDef(h.deps, nil).Handler(batchCtx(testBatchID(1)), input)
	if err != nil {
		t.Fatalf("async borrowed handler error: %v", err)
	}
	ack := raw.(tool.ExecutionResult).Value.(AckResult)
	req := recv(t, started, "borrowed async runner")
	close(release)
	recv(t, sink.ch, "borrowed async completion")
	report := ack.WorktreeFrom
	if report == nil {
		t.Fatal("ack WorktreeFrom is nil")
	}
	if report.AgentID != "src" || report.Path != providerRelativeWorktreePath(h.repo, h.want.Path) {
		t.Errorf("ack identity = (%q, %q), want src at project-relative path", report.AgentID, report.Path)
	}
	if report.Revision != "" || report.Dirty || report.TreeChanged || report.EndRevision != "" || len(report.ChangedPaths) != 0 || report.ChangedPathsOmitted != 0 {
		t.Errorf("ack report = %+v, want identity only", report)
	}
	keys, data := marshalKeys(t, report)
	assertKeys(t, keys, data, []string{"agent_id", "path"}, []string{"revision", "dirty", "tree_changed", "end_revision", "changed_paths", "changed_paths_omitted"})
	// The borrowed root must stay out of every owned field the run reports.
	if got := req.Prompt.ProjectRoot; got != h.want.Path {
		t.Errorf("child prompt project root = %q, want borrowed %q", got, h.want.Path)
	}
	if entry := ledgerEntryFor(t, h.super, ack.AgentID); entry.WorktreePath != "" {
		t.Errorf("ledger WorktreePath = %q, want empty", entry.WorktreePath)
	}
}

func TestSuperviseDelegateWorktreeFromStartCaptureFailureIsExplicit(t *testing.T) {
	t.Parallel()
	runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
		t.Error("runner ran after the start fingerprint read failed")
		return successRunState(), nil
	}}
	h := newBorrowedRunHarness(t, runner, 1)
	// A corrupt index leaves the branch check (liveness) passing while the
	// fingerprint's status read fails, so capture fails on its own.
	gitPointer, err := os.ReadFile(filepath.Join(h.want.Path, ".git"))
	if err != nil {
		t.Fatalf("read worktree git pointer: %v", err)
	}
	gitDir := strings.TrimSpace(strings.TrimPrefix(string(gitPointer), "gitdir:"))
	if err := os.WriteFile(filepath.Join(gitDir, "index"), []byte("not an index"), 0o644); err != nil {
		t.Fatalf("corrupt worktree index: %v", err)
	}
	events := &recordingEventSink{}
	h.deps.Events = events
	const childID = "borrowed-unreadable"
	input := subAgentTask(AgentTypeReview, "review the borrowed tree")
	input["worktree_from"] = "src"
	_, err = SubAgentToolDef(h.deps, nil).Handler(agent.WithDelegationAgentID(batchCtx(testBatchID(1)), childID), input)
	if err == nil {
		t.Fatal("borrowed run succeeded with an unreadable start worktree")
	}
	wantPrefix := "worktree_from: read src's worktree: "
	if !strings.HasPrefix(err.Error(), wantPrefix) {
		t.Fatalf("error = %q, want prefix %q", err.Error(), wantPrefix)
	}
	if !tool.IsModelGuidance(err) {
		t.Error("start capture error is not model guidance")
	}
	traces := h.super.traceStore()
	traces.mu.Lock()
	_, retained := traces.retained[childID]
	traces.mu.Unlock()
	if retained {
		t.Error("start capture failure left the child trace writer retained")
	}
	failedEvent := false
	for _, event := range events.Events() {
		if event.Type == evt.EventTypeDelegationFailed {
			failedEvent = true
		}
	}
	if !failedEvent {
		t.Error("start capture failure did not emit a DelegationFailed event")
	}
}

// TestWrapBorrowedExecuteKeepsResumableTrace guards a resumable child whose
// retained trace writer a failed borrowed preflight must leave reactivatable.
func TestWrapBorrowedExecuteKeepsResumableTrace(t *testing.T) {
	t.Parallel()
	const agentID = "borrower-resumable"
	s := NewSupervisor(SupervisorOptions{MaxParallel: 1})
	missing := &BorrowedWorktree{SourceAgentID: "src", Path: filepath.Join(t.TempDir(), "gone"), Branch: "delegate/src"}
	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:         Spec{AgentID: agentID, AgentType: AgentTypeReview, WorktreeFrom: missing},
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "initial"}},
	})
	traces := s.traceStore()
	if w := traces.newWriter(t.TempDir(), agentID, "sess-resumable"); w == nil {
		t.Fatal("newWriter returned nil")
	}
	t.Cleanup(func() { traces.removeAndClose(agentID) })
	// First run ended: SpawnDelegate read the counters and closed the writer,
	// leaving it retained for follow_up.
	if traces.fields(agentID) == nil {
		t.Fatal("fields returned nil for the registered writer")
	}
	events := &recordingEventSink{}
	deps := SpecializedToolDeps{SubAgentHandlerDeps: SubAgentHandlerDeps{Supervisor: s, SessionStore: store, Events: events}}
	_, err := wrapBorrowedExecute(deps, Spec{AgentID: agentID, AgentType: AgentTypeReview, WorktreeFrom: missing}, func(context.Context) (tool.ExecutionResult, error) {
		t.Error("borrowed Execute inner ran after verification failed")
		return tool.ExecutionResult{}, nil
	})(context.Background())
	if err == nil {
		t.Fatal("borrowed preflight succeeded with a missing source worktree")
	}
	if err := traces.reactivate(agentID); err != nil {
		t.Fatalf("reactivate retained trace after rejected borrowed start: %v", err)
	}
	if w := traces.take(agentID); w == nil {
		t.Error("rejected borrowed start dropped the resumable child's retained trace writer")
	} else {
		// take hands over close duty; an open file blocks TempDir cleanup on Windows.
		w.close()
	}
	failedEvent := false
	for _, event := range events.Events() {
		if event.Type == evt.EventTypeDelegationFailed {
			failedEvent = true
		}
	}
	if !failedEvent {
		t.Error("rejected borrowed start did not emit a DelegationFailed event")
	}
}

// TestWrapBorrowedExecutePublishesEndFingerprint guards the storage contract: a
// successful borrowed run publishes its end fingerprint after the inner run
// saved the session, and a failed end read clears an earlier fingerprint.
func TestWrapBorrowedExecutePublishesEndFingerprint(t *testing.T) {
	t.Parallel()
	t.Run("stores after inner save", func(t *testing.T) {
		t.Parallel()
		const agentID = "borrower-end"
		h := newBorrowedRunHarness(t, &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
			return successRunState(), nil
		}}, 1)
		spec := Spec{AgentID: agentID, AgentType: AgentTypeReview, WorktreeFrom: h.want}
		_, err := wrapBorrowedExecute(h.deps, spec, func(context.Context) (tool.ExecutionResult, error) {
			h.store.Save(&ChildSession{
				Spec:         spec,
				Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "saved by the inner run"}},
			})
			if err := os.WriteFile(filepath.Join(h.want.Path, "borrowed.txt"), []byte("changed\n"), 0o644); err != nil {
				t.Fatalf("write borrowed file: %v", err)
			}
			return tool.ExecutionResult{Value: Result{Status: StatusComplete, AgentID: agentID}}, nil
		})(context.Background())
		if err != nil {
			t.Fatalf("wrapped borrowed run error: %v", err)
		}
		want, err := captureWorktreeFingerprintHost(context.Background(), h.want.Path, h.deps.HostGitOptions)
		if err != nil {
			t.Fatalf("capture expected end fingerprint: %v", err)
		}
		if _, ok := h.store.Get(agentID); !ok {
			t.Fatalf("child session %q not stored", agentID)
		}
		baseline := h.store.WorktreeFromEnd(agentID)
		if baseline.state != worktreeFromEndKnown {
			t.Fatalf("baseline state = %d after a successful borrowed run, want known", baseline.state)
		}
		if !reflect.DeepEqual(baseline.fp, want) {
			t.Errorf("baseline fingerprint = %+v, want %+v", baseline.fp, want)
		}
	})
	t.Run("end capture error records unknown baseline", func(t *testing.T) {
		t.Parallel()
		const agentID = "borrower-end-error"
		runner := &mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
			return successRunState(), nil
		}}
		h := newBorrowedRunHarness(t, runner, 1)
		spec := Spec{AgentID: agentID, AgentType: AgentTypeReview, WorktreeFrom: h.want}
		previous := &ChildSession{Spec: spec}
		h.store.Save(previous)
		h.store.SetWorktreeFromEnd(agentID, &worktreeFingerprint{Head: "previous-end"})
		_, err := wrapBorrowedExecute(h.deps, spec, func(context.Context) (tool.ExecutionResult, error) {
			// Corrupting the index passes the start read and fails only the end read.
			pointer, err := os.ReadFile(filepath.Join(h.want.Path, ".git"))
			if err != nil {
				t.Fatalf("read worktree git pointer: %v", err)
			}
			gitDir := strings.TrimSpace(strings.TrimPrefix(string(pointer), "gitdir:"))
			if err := os.WriteFile(filepath.Join(gitDir, "index"), []byte("not an index"), 0o644); err != nil {
				t.Fatalf("corrupt worktree index: %v", err)
			}
			if !h.store.Update(agentID, SessionUpdateParams{Conversation: previous.Conversation}) {
				t.Fatal("session update failed before end capture")
			}
			return tool.ExecutionResult{Value: Result{Status: StatusComplete, AgentID: agentID}}, nil
		})(context.Background())
		if err != nil {
			t.Fatalf("wrapped borrowed run error: %v", err)
		}
		if _, ok := h.store.Get(agentID); !ok {
			t.Fatalf("child session %q not stored", agentID)
		}
		if baseline := h.store.WorktreeFromEnd(agentID); baseline.state != worktreeFromEndUnknown {
			t.Errorf("baseline = %+v, want unknown after end capture failure", baseline)
		}
	})
}

// TestWrapBorrowedExecuteFinishesOnError guards the error path: an inner error
// still captures the end state and publishes the follow-up baseline, and the
// error reaches the caller unchanged.
func TestWrapBorrowedExecuteFinishesOnError(t *testing.T) {
	t.Parallel()
	const agentID = "borrower-error"
	h := newBorrowedRunHarness(t, &mockRunner{}, 1)
	spec := Spec{AgentID: agentID, AgentType: AgentTypeReview, WorktreeFrom: h.want}
	runErr := errors.New("child run failed")
	got, err := wrapBorrowedExecute(h.deps, spec, func(context.Context) (tool.ExecutionResult, error) {
		h.store.Save(&ChildSession{
			Spec:         spec,
			Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "saved by the inner run"}},
		})
		if writeErr := os.WriteFile(filepath.Join(h.want.Path, "borrowed.txt"), []byte("changed\n"), 0o644); writeErr != nil {
			t.Fatalf("write borrowed file: %v", writeErr)
		}
		return tool.ExecutionResult{}, runErr
	})(context.Background())
	if !errors.Is(err, runErr) {
		t.Fatalf("wrapped error = %v, want %v", err, runErr)
	}
	if got != (tool.ExecutionResult{}) {
		t.Errorf("result = %+v, want the empty error-path result", got)
	}
	want, captureErr := captureWorktreeFingerprintHost(context.Background(), h.want.Path, h.deps.HostGitOptions)
	if captureErr != nil {
		t.Fatalf("capture expected end fingerprint: %v", captureErr)
	}
	baseline := h.store.WorktreeFromEnd(agentID)
	if baseline.state != worktreeFromEndKnown || !reflect.DeepEqual(baseline.fp, want) {
		t.Errorf("baseline after failed run = %+v, want known %+v", baseline, want)
	}
}

func TestBootstrapRootWorkDirBorrowedOnlyForBorrowerTypes(t *testing.T) {
	t.Parallel()
	borrowed := &BorrowedWorktree{SourceAgentID: "src", Path: "/wt/src", Branch: "delegate/src"}
	root := bootstrapRoot{borrowed: borrowed}
	for _, agentType := range []AgentType{AgentTypeExplore, AgentTypeEvaluate, AgentTypeReview, AgentTypeSanityCheck} {
		if got := root.workDir(agentType, "/parent"); got != borrowed.Path {
			t.Errorf("workDir(%q) = %q, want borrowed %q", agentType, got, borrowed.Path)
		}
	}
	for _, agentType := range []AgentType{AgentTypeCode, AgentTypeDocumentor, AgentTypeResearch, AgentTypeVision} {
		if got := root.workDir(agentType, "/parent"); got != "/parent" {
			t.Errorf("workDir(%q) = %q, want the parent root for an ineligible type", agentType, got)
		}
	}
}
