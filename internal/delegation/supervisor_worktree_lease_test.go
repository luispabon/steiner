package delegation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/luispabon/steiner/internal/tool"
)

const (
	borrowSourceBlocked = "worktree_from: src is running, queued, or has a result you have not received; wait for its result first"
)

// leaseTestChild is a job whose Execute signals started and then blocks until
// release is closed or its context is cancelled.
type leaseTestChild struct {
	job     ChildJob
	started chan struct{}
	release chan struct{}
}

func newLeaseTestChild(id string, borrowed *BorrowedWorktree) *leaseTestChild {
	c := &leaseTestChild{started: make(chan struct{}), release: make(chan struct{})}
	c.job = ChildJob{
		AgentID:          id,
		AgentType:        AgentTypeExplore,
		ParentCallID:     "call-" + id,
		ObjectivePreview: "objective " + id,
		Borrowed:         borrowed,
		Execute: func(ctx context.Context) (tool.ExecutionResult, error) {
			close(c.started)
			select {
			case <-c.release:
				return tool.ExecutionResult{Value: Result{AgentID: id, Status: StatusComplete, Output: "out-" + id}}, nil
			case <-ctx.Done():
				return tool.ExecutionResult{Value: Result{AgentID: id, Status: StatusCancelled}}, nil
			}
		},
		OnCancelledBeforeStart: func() tool.ExecutionResult {
			return tool.ExecutionResult{Value: Result{AgentID: id, Status: StatusCancelled}}
		},
	}
	return c
}

func (c *leaseTestChild) spawn(t *testing.T, s *Supervisor) SpawnTicket {
	t.Helper()
	ticket, _, err := s.Spawn(context.Background(), c.job)
	if err != nil {
		t.Fatalf("Spawn(%s): %v", c.job.AgentID, err)
	}
	return ticket
}

func borrowSrc() *BorrowedWorktree {
	return &BorrowedWorktree{SourceAgentID: "src", Path: testWorktreeDir("src"), Branch: "delegate/src"}
}

func assertBorrowRejected(t *testing.T, s *Supervisor, job ChildJob, wantMsg string) {
	t.Helper()
	_, admission, err := s.Spawn(context.Background(), job)
	if err == nil {
		t.Fatalf("Spawn(%s) succeeded, want rejection", job.AgentID)
	}
	if err.Error() != wantMsg {
		t.Fatalf("Spawn(%s) err = %q, want %q", job.AgentID, err.Error(), wantMsg)
	}
	if !tool.IsModelGuidance(err) {
		t.Fatalf("Spawn(%s) err = %v, want model guidance", job.AgentID, err)
	}
	if admission == nil || admission.Status != tool.DelegationAdmissionRejected {
		t.Fatalf("admission = %+v, want rejected", admission)
	}
	if got := tool.DelegationAdmissionFromError(err); got == nil || got.Status != tool.DelegationAdmissionRejected {
		t.Fatalf("error admission = %+v, want rejected", got)
	}
	if state := jobFor(s, job.AgentID); state != nil {
		t.Fatalf("rejected job %s left state in the supervisor", job.AgentID)
	}
}

func assertBorrowAdmitted(t *testing.T, s *Supervisor, c *leaseTestChild) {
	t.Helper()
	c.spawn(t, s)
	<-c.started
	close(c.release)
	waitFinished(t, s, c.job.AgentID)
	s.MarkDelivered([]string{c.job.ParentCallID})
}

func stateBorrowedAndWorktree(t *testing.T, s *Supervisor, id string) (*BorrowedWorktree, CodeWorktree) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.jobs[id]
	if !ok {
		t.Fatalf("job %q not found", id)
	}
	return state.job.Borrowed, state.worktree
}

func TestSupervisorWorktreeBorrowSourceBlocksInheritor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		arrange func(t *testing.T, s *Supervisor)
	}{
		{name: "source running", arrange: func(t *testing.T, s *Supervisor) {
			src := newAsyncChild("src", "")
			spawnAsync(context.Background(), t, s, src)
			<-src.started
		}},
		{name: "source queued", arrange: func(t *testing.T, s *Supervisor) {
			blocker := newAsyncChild("blocker", "")
			spawnAsync(context.Background(), t, s, blocker)
			<-blocker.started
			src := newAsyncChild("src", "")
			spawnAsync(context.Background(), t, s, src)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, _ := newAsyncSupervisor(1)
			defer s.Shutdown(context.Background(), CancelCauseSystem)
			tt.arrange(t, s)
			inh := newLeaseTestChild("inh", borrowSrc())
			assertBorrowRejected(t, s, inh.job, borrowSourceBlocked)
		})
	}
}

func TestSupervisorWorktreeBorrowHolderBlocksSource(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		holderQueued bool
	}{
		{name: "holder running", holderQueued: false},
		{name: "holder queued", holderQueued: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, _ := newAsyncSupervisor(1)
			defer s.Shutdown(context.Background(), CancelCauseSystem)
			if tt.holderQueued {
				blocker := newAsyncChild("blocker", "")
				spawnAsync(context.Background(), t, s, blocker)
				<-blocker.started
			}
			inh := newLeaseTestChild("inh", borrowSrc())
			inh.spawn(t, s)
			if !tt.holderQueued {
				<-inh.started
			}
			source := newLeaseTestChild("src", nil)
			source.job.AgentType = AgentTypeCode
			assertBorrowRejected(t, s, source.job, "src's worktree is in use by inh (worktree_from); wait for their results before continuing src")
		})
	}
}

func TestSupervisorWorktreeLeaseRelease(t *testing.T) {
	t.Parallel()
	t.Run("source completion undelivered", func(t *testing.T) {
		t.Parallel()
		s, sink := newAsyncSupervisor(1)
		defer s.Shutdown(context.Background(), CancelCauseSystem)
		src := newAsyncChild("src", "")
		spawnAsync(context.Background(), t, s, src)
		<-src.started
		close(src.release)
		recv(t, sink.ch, "src completion")
		waitFinished(t, s, "src")

		// The source is done even though the parent has not consumed its
		// completion yet, so its lease has already released.
		inh := newLeaseTestChild("inh", borrowSrc())
		assertBorrowAdmitted(t, s, inh)
		s.MarkDelivered([]string{"call-src"})
	})
	t.Run("undelivered holder completion", func(t *testing.T) {
		t.Parallel()
		s, sink := newAsyncSupervisor(2)
		defer s.Shutdown(context.Background(), CancelCauseSystem)
		inh := newLeaseTestChild("inh", borrowSrc())
		inh.spawn(t, s)
		<-inh.started
		source := newLeaseTestChild("src", nil)
		source.job.AgentType = AgentTypeCode
		assertBorrowRejected(t, s, source.job, "src's worktree is in use by inh (worktree_from); wait for their results before continuing src")
		close(inh.release)
		recv(t, sink.ch, "inh completion")
		waitFinished(t, s, "inh")

		// The completed inheritor released its lease before delivery.
		assertBorrowAdmitted(t, s, source)
		s.MarkDelivered([]string{"call-inh"})
	})
	t.Run("queued cancel", func(t *testing.T) {
		t.Parallel()
		s, sink := newAsyncSupervisor(1)
		defer s.Shutdown(context.Background(), CancelCauseSystem)
		blocker := newAsyncChild("blocker", "")
		spawnAsync(context.Background(), t, s, blocker)
		<-blocker.started
		src := newAsyncChild("src", "")
		spawnAsync(context.Background(), t, s, src)
		if out := s.CancelAgent("src", false, CancelCauseUser); out != CancelAccepted {
			t.Fatalf("CancelAgent(src) = %v, want CancelAccepted", out)
		}
		recv(t, sink.ch, "cancelled src completion")
		waitFinished(t, s, "src")

		close(blocker.release)
		waitFinished(t, s, "blocker")
		// The cancelled source finished, so its lease released even though its
		// completion is still undelivered.
		inh := newLeaseTestChild("inh", borrowSrc())
		assertBorrowAdmitted(t, s, inh)
		s.MarkDelivered([]string{"call-src", "call-blocker"})
	})
	t.Run("prepare failure", func(t *testing.T) {
		t.Parallel()
		s, _ := newAsyncSupervisor(2)
		defer s.Shutdown(context.Background(), CancelCauseSystem)
		_, err := s.SpawnAndWait(context.Background(), ChildJob{
			AgentID: "src",
			Prepare: func(context.Context) (CodeWorktree, error) { return CodeWorktree{}, errors.New("prepare failed") },
		})
		if err == nil {
			t.Fatal("SpawnAndWait with failing Prepare succeeded, want error")
		}
		inh := newLeaseTestChild("inh", borrowSrc())
		assertBorrowAdmitted(t, s, inh)
	})
	t.Run("blocking SpawnAndWait", func(t *testing.T) {
		t.Parallel()
		s, _ := newTestSupervisor(2, 0)
		defer s.Shutdown(context.Background(), CancelCauseSystem)
		src := newLeaseTestChild("src", nil)
		waiter := spawn(context.Background(), s, src.job)
		<-src.started
		inh := newLeaseTestChild("inh", borrowSrc())
		assertBorrowRejected(t, s, inh.job, borrowSourceBlocked)
		close(src.release)
		if got := recv(t, waiter, "src result"); got.err != nil {
			t.Fatalf("src err = %v, want nil", got.err)
		}
		assertBorrowAdmitted(t, s, inh)
	})
}

func TestSupervisorWorktreeLeaseCapRejectionDoesNotLease(t *testing.T) {
	t.Parallel()
	s, sink := newAsyncSupervisor(1)
	defer s.Shutdown(context.Background(), CancelCauseSystem)
	a, b := newLeaseTestChild("a", nil), newLeaseTestChild("b", nil)
	a.spawn(t, s)
	<-a.started
	b.spawn(t, s)

	inh := newLeaseTestChild("inh", borrowSrc())
	_, _, err := s.Spawn(context.Background(), inh.job)
	if !errors.Is(err, ErrOutstandingCap) {
		t.Fatalf("Spawn(inh) err = %v, want ErrOutstandingCap", err)
	}
	if state := jobFor(s, "inh"); state != nil {
		t.Fatal("cap-rejected job left state in the supervisor")
	}

	close(a.release)
	recv(t, sink.ch, "a completion")
	s.MarkDelivered([]string{"call-a"})
	<-b.started

	// The rejected inheritor never held the lease, so the source is admitted.
	source := newLeaseTestChild("src", nil)
	ticket := source.spawn(t, s)
	if ticket.AgentID != "src" {
		t.Fatalf("ticket = %+v, want src", ticket)
	}
}

func TestSupervisorWorktreeLeaseConflictPrecedesCap(t *testing.T) {
	t.Parallel()
	s, _ := newAsyncSupervisor(1)
	defer s.Shutdown(context.Background(), CancelCauseSystem)
	src := newLeaseTestChild("src", nil)
	src.spawn(t, s)
	<-src.started
	other := newLeaseTestChild("other", nil)
	other.spawn(t, s)

	inh := newLeaseTestChild("inh", borrowSrc())
	_, _, err := s.Spawn(context.Background(), inh.job)
	if err == nil || errors.Is(err, ErrOutstandingCap) {
		t.Fatalf("Spawn(inh) err = %v, want the worktree_from conflict before the cap", err)
	}
	if err.Error() != borrowSourceBlocked || !tool.IsModelGuidance(err) {
		t.Fatalf("Spawn(inh) err = %v, want %q marked as guidance", err, borrowSourceBlocked)
	}
}

func TestSupervisorWorktreeLeaseAdmitsMultipleInheritors(t *testing.T) {
	t.Parallel()
	for i := 0; i < 16; i++ {
		func() {
			s, _ := newAsyncSupervisor(2)
			defer s.Shutdown(context.Background(), CancelCauseSystem)
			inhA := newLeaseTestChild("inh-a", borrowSrc())
			inhB := newLeaseTestChild("inh-b", borrowSrc())
			start := make(chan struct{})
			errs := make(chan error, 2)
			for _, c := range []*leaseTestChild{inhA, inhB} {
				go func(c *leaseTestChild) {
					<-start
					_, _, err := s.Spawn(context.Background(), c.job)
					errs <- err
				}(c)
			}
			close(start)
			for i := 0; i < 2; i++ {
				if err := <-errs; err != nil {
					t.Fatalf("Spawn(inheritor) = %v, want both admitted", err)
				}
			}
			<-inhA.started
			<-inhB.started
			close(inhA.release)
			close(inhB.release)
			waitFinished(t, s, "inh-a")
			waitFinished(t, s, "inh-b")
			s.MarkDelivered([]string{"call-inh-a", "call-inh-b"})
		}()
	}
}

func TestSupervisorWorktreeLeaseSourceInheritorRace(t *testing.T) {
	t.Parallel()
	type outcome struct {
		id  string
		err error
	}
	for i := 0; i < 16; i++ {
		func() {
			s, _ := newTestSupervisor(2, 0)
			defer s.Shutdown(context.Background(), CancelCauseSystem)
			source := newLeaseTestChild("src", nil)
			source.job.AgentType = AgentTypeCode
			inheritor := newLeaseTestChild("inh", borrowSrc())
			start := make(chan struct{})
			outcomes := make(chan outcome, 2)
			for _, c := range []*leaseTestChild{source, inheritor} {
				go func(c *leaseTestChild) {
					<-start
					_, _, err := s.Spawn(context.Background(), c.job)
					outcomes <- outcome{id: c.job.AgentID, err: err}
				}(c)
			}
			close(start)
			first, second := <-outcomes, <-outcomes
			admitted, rejected := first, second
			if first.err != nil {
				admitted, rejected = second, first
			}
			if admitted.err != nil || rejected.err == nil {
				t.Fatalf("outcomes = %+v, want exactly one admission", []outcome{first, second})
			}
			var want string
			switch rejected.id {
			case "inh":
				want = borrowSourceBlocked
			case "src":
				want = "src's worktree is in use by inh (worktree_from); wait for their results before continuing src"
			default:
				t.Fatalf("unexpected rejected job %q", rejected.id)
			}
			if rejected.err.Error() != want || !tool.IsModelGuidance(rejected.err) {
				t.Fatalf("rejected %s err = %v, want %q marked as guidance", rejected.id, rejected.err, want)
			}
			if state := jobFor(s, rejected.id); state != nil {
				t.Fatalf("rejected job %s left state in the supervisor", rejected.id)
			}
		}()
	}
}

func TestSupervisorWorktreeLeaseProtectsBorrowedPaths(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	borrowedPath := filepath.Join(root, "wt-src")
	if err := os.MkdirAll(borrowedPath, 0o755); err != nil {
		t.Fatal(err)
	}
	canonical := canonicalWorktreePath(borrowedPath)
	alias := borrowedPath + string(filepath.Separator) + "." + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(borrowedPath)

	s, _ := newTestSupervisor(3, 0)
	defer s.Shutdown(context.Background(), CancelCauseSystem)
	owned := newLeaseTestChild("owner", nil)
	ownedPath := filepath.Join(root, "wt-owner")
	if err := os.MkdirAll(ownedPath, 0o755); err != nil {
		t.Fatal(err)
	}
	owned.job.Worktree = CodeWorktree{Path: ownedPath, Branch: "delegate/owner"}
	c1 := newLeaseTestChild("borrow-1", &BorrowedWorktree{SourceAgentID: "src-1", Path: borrowedPath, Branch: "delegate/src"})
	c2 := newLeaseTestChild("borrow-2", &BorrowedWorktree{SourceAgentID: "src-2", Path: alias, Branch: "delegate/src"})
	owned.spawn(t, s)
	c1.spawn(t, s)
	c2.spawn(t, s)
	<-owned.started
	<-c1.started
	<-c2.started

	if got := s.ProtectedWorktrees(); !reflect.DeepEqual(got, []string{canonical}) {
		t.Fatalf("ProtectedWorktrees = %v, want [%s]", got, canonical)
	}
	if borrowed, worktree := stateBorrowedAndWorktree(t, s, "borrow-1"); borrowed == nil || worktree.Path != "" || worktree.Branch != "" {
		t.Fatalf("borrow-1 borrowed = %+v, owned worktree = %+v; want borrowed set and owned path empty", borrowed, worktree)
	}

	close(c1.release)
	waitFinished(t, s, "borrow-1")
	if got := s.ProtectedWorktrees(); !reflect.DeepEqual(got, []string{canonical}) {
		t.Fatalf("ProtectedWorktrees with borrow-2 still running = %v, want [%s]", got, canonical)
	}
	close(c2.release)
	waitFinished(t, s, "borrow-2")
	// Both completed jobs are phaseDone, so their borrowed paths leave the
	// protected set before delivery.
	if got := s.ProtectedWorktrees(); len(got) != 0 {
		t.Fatalf("ProtectedWorktrees after completion before delivery = %v, want none", got)
	}
	s.MarkDelivered([]string{"call-borrow-1", "call-borrow-2"})
	if got := s.ProtectedWorktrees(); len(got) != 0 {
		t.Fatalf("ProtectedWorktrees after delivery = %v, want none", got)
	}
}

func TestSupervisorProtectedWorktreesUnionsRecordedAndBorrowed(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	protectedPath := filepath.Join(root, "kept")
	borrowedPath := filepath.Join(root, "borrowed")
	donePath := filepath.Join(root, "done")
	for _, path := range []string{protectedPath, borrowedPath, donePath} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	aliasOfProtected := protectedPath + string(filepath.Separator) + "." + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(protectedPath)

	s, _ := newTestSupervisor(1, 0)
	s.mu.Lock()
	s.protected[protectedPath] = struct{}{}
	s.jobs["b1"] = &jobState{job: ChildJob{AgentID: "b1", Borrowed: &BorrowedWorktree{SourceAgentID: "s1", Path: borrowedPath}}}
	s.jobs["b2"] = &jobState{job: ChildJob{AgentID: "b2", Borrowed: &BorrowedWorktree{SourceAgentID: "s2", Path: aliasOfProtected}}}
	s.jobs["b3"] = &jobState{phase: phaseDone, job: ChildJob{AgentID: "b3", Borrowed: &BorrowedWorktree{SourceAgentID: "s3", Path: donePath}}}
	s.mu.Unlock()

	want := []string{canonicalWorktreePath(borrowedPath), protectedPath}
	sort.Strings(want)
	if got := s.ProtectedWorktrees(); !reflect.DeepEqual(got, want) {
		t.Fatalf("ProtectedWorktrees = %v, want %v", got, want)
	}
}

func TestSupervisorWorktreeLeaseHolderListSortedAndSelfSkipped(t *testing.T) {
	t.Parallel()
	s, _ := newTestSupervisor(2, 0)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs["holder-b"] = &jobState{job: ChildJob{AgentID: "holder-b", Borrowed: borrowSrc()}}
	s.jobs["holder-a"] = &jobState{job: ChildJob{AgentID: "holder-a", Borrowed: borrowSrc()}}
	s.jobs["holder-done"] = &jobState{phase: phaseDone, job: ChildJob{AgentID: "holder-done", Borrowed: borrowSrc()}}

	// An incoming inheritor is keyed by its own ID, so holders of the same
	// source do not block it.
	if err := s.borrowConflictLocked(ChildJob{AgentID: "inh", AgentType: AgentTypeReview, Borrowed: borrowSrc()}); err != nil {
		t.Fatalf("second inheritor conflict = %v, want nil", err)
	}
	// The incoming source is blocked by its live holders in sorted ID order;
	// the completed holder no longer holds the worktree.
	want := "src's worktree is in use by holder-a, holder-b (worktree_from); wait for their results before continuing src"
	if err := s.borrowConflictLocked(ChildJob{AgentID: "src", AgentType: AgentTypeCode}); err == nil || err.Error() != want || !tool.IsModelGuidance(err) {
		t.Fatalf("source conflict err = %v, want %q marked as guidance", err, want)
	}

	// A job's own state is skipped in both scans: a holder does not conflict
	// with its own borrow, and a source does not conflict with its own state.
	s.jobs["self"] = &jobState{job: ChildJob{AgentID: "self", Borrowed: &BorrowedWorktree{SourceAgentID: "self"}}}
	if err := s.borrowConflictLocked(ChildJob{AgentID: "self", AgentType: AgentTypeCode}); err != nil {
		t.Fatalf("self holder conflict = %v, want nil", err)
	}
	s.jobs["live-src"] = &jobState{job: ChildJob{AgentID: "live-src"}}
	if err := s.borrowConflictLocked(ChildJob{AgentID: "live-src", AgentType: AgentTypeCode, Borrowed: &BorrowedWorktree{SourceAgentID: "live-src"}}); err != nil {
		t.Fatalf("self source conflict = %v, want nil", err)
	}

	// A done source does not block an inheritor; a non-done source does.
	s.jobs["done-src"] = &jobState{phase: phaseDone, job: ChildJob{AgentID: "done-src"}}
	if err := s.borrowConflictLocked(ChildJob{AgentID: "inh-done", AgentType: AgentTypeReview, Borrowed: &BorrowedWorktree{SourceAgentID: "done-src"}}); err != nil {
		t.Fatalf("inheritor of done source conflict = %v, want nil", err)
	}
	if err := s.borrowConflictLocked(ChildJob{AgentID: "inh-live", AgentType: AgentTypeReview, Borrowed: &BorrowedWorktree{SourceAgentID: "live-src"}}); err == nil || err.Error() != "worktree_from: live-src is running, queued, or has a result you have not received; wait for its result first" {
		t.Fatalf("inheritor of live source err = %v, want live-src blocked", err)
	}
}

// TestSupervisorBorrowHoldersSkipNonWorktreeIncoming guards the holder scan
// shortcut: only an incoming UsesWorktree job owns a worktree, so another type
// skips the scan while a code job with the same ID is still blocked.
func TestSupervisorBorrowHoldersSkipNonWorktreeIncoming(t *testing.T) {
	t.Parallel()
	s, _ := newTestSupervisor(2, 0)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.jobs["holder"] = &jobState{job: ChildJob{AgentID: "holder", Borrowed: borrowSrc()}}

	if err := s.borrowConflictLocked(ChildJob{AgentID: "src", AgentType: AgentTypeReview}); err != nil {
		t.Fatalf("non-worktree incoming conflict = %v, want nil", err)
	}
	want := "src's worktree is in use by holder (worktree_from); wait for their results before continuing src"
	if err := s.borrowConflictLocked(ChildJob{AgentID: "src", AgentType: AgentTypeCode}); err == nil || err.Error() != want {
		t.Fatalf("code incoming conflict = %v, want %q", err, want)
	}
}

func TestSupervisorLedgerProjectsBorrowedSource(t *testing.T) {
	t.Parallel()
	s, _ := newTestSupervisor(2, 0)
	inheritor := newLeaseTestChild("inh", borrowSrc())
	inheritor.spawn(t, s)
	<-inheritor.started

	ledger := s.Ledger()
	if len(ledger) != 1 {
		t.Fatalf("Ledger() len = %d, want 1", len(ledger))
	}
	if ledger[0].WorktreeFrom != "src" {
		t.Fatalf("WorktreeFrom = %q, want src", ledger[0].WorktreeFrom)
	}
	if ledger[0].WorktreePath != "" {
		t.Fatalf("WorktreePath = %q, want empty for a borrowed worktree", ledger[0].WorktreePath)
	}

	close(inheritor.release)
	waitFinished(t, s, inheritor.job.AgentID)
}

func TestSuperviseDelegateCarriesWorktreeFrom(t *testing.T) {
	t.Parallel()
	repo := setupTestRepo(t)
	planted := plantWorktree(t, repo, "src")
	borrowed := &BorrowedWorktree{SourceAgentID: "src", Path: canonicalWorktreePath(planted.Path), Branch: planted.Branch}
	s, _ := newTestSupervisor(2, 0)
	started := make(chan struct{})
	release := make(chan struct{})
	outcome := make(chan spawnResult, 1)
	go func() {
		result, err := superviseDelegate(context.Background(), SubAgentHandlerDeps{Supervisor: s}, Spec{
			AgentID:      "inh",
			AgentType:    AgentTypeExplore,
			WorktreeFrom: borrowed,
		}, "", CodeWorktree{}, nil, func(context.Context) (tool.ExecutionResult, error) {
			close(started)
			<-release
			return tool.ExecutionResult{}, nil
		}, func() tool.ExecutionResult { return tool.ExecutionResult{} }, nil)
		outcome <- spawnResult{result: result, err: err}
	}()
	<-started

	gotBorrowed, owned := stateBorrowedAndWorktree(t, s, "inh")
	if gotBorrowed != borrowed {
		t.Fatalf("job.Borrowed = %+v, want %+v", gotBorrowed, borrowed)
	}
	if owned.Path != "" || owned.Branch != "" {
		t.Fatalf("owned worktree = %+v, want zero; borrowed data must not fill it", owned)
	}
	source := newLeaseTestChild("src", nil)
	source.job.AgentType = AgentTypeCode
	assertBorrowRejected(t, s, source.job, "src's worktree is in use by inh (worktree_from); wait for their results before continuing src")
	close(release)
	if got := recv(t, outcome, "superviseDelegate result"); got.err != nil {
		t.Fatalf("superviseDelegate err = %v", got.err)
	}
}
