package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

// startClaudeSubSession creates a session's private directory, optional MCP
// host, system-prompt file, child process and event router. Any failure tears
// down everything created so far and returns the error, so a partially started
// session never leaks a process, host or directory.
func startClaudeSubSession(ctx context.Context, p *ClaudeSubscriptionPool, key string, spec claudeSubStartSpec, cli claudeSubCLI) (*claudeSubSession, error) {
	dir, err := os.MkdirTemp("", "steiner-claudesub-*")
	if err != nil {
		return nil, fmt.Errorf("create claude_subscription session dir: %w", err)
	}
	s := &claudeSubSession{
		pool:          p,
		reportCleanup: p.logOverageCloseError,
		key:           key,
		advisor:       claudeSubSessionIsAdvisor(key),
		dir:           dir,
		model:         spec.Model,
		effort:        spec.Effort,
		resume:        spec.Resume,
		sync:          &claudeSubSync{},
		audit:         &claudeSubDeliveryAudit{},
		call:          make(chan struct{}, 1),
		gone:          make(chan struct{}),
		lastUsed:      time.Now(),
		removeAll:     p.removeAll,
		closeHost:     p.closeHost,
		removeJob:     p.newCleanupJob(),
		hostJob:       p.newCleanupJob(),
		teardownJob:   p.newCleanupJob(),
	}
	s.call <- struct{}{}

	// Secure the directory before it holds anything. A failure to make it 0o700
	// is a security failure, and the directory is already pool-owned: return the
	// partial session with the error so acquire's settlement transaction runs the
	// same independently bounded cleanup and unresolved ownership accounting as
	// every other partial start instead of removing it by hand and dropping it.
	// If that cleanup also fails, the pool keeps ownership, fails closed, and
	// Close reports the retained error.
	if err := p.chmod(dir, 0o700); err != nil {
		return s, fmt.Errorf("secure claude_subscription session dir: %w", err)
	}

	spawnOpts := claudeSubSpawnOptions{Model: spec.Model, Persist: spec.Persist, Resume: spec.Resume, MaxTurns: spec.MaxTurns}
	spawnOpts.Effort, spawnOpts.ThinkingDisabled = claudeSubEffort(spec.Effort)

	// The MCP host and --mcp-config exist only when steiner has tools to
	// publish. An advisor session never publishes one, even if the caller
	// passed tools: its process is deliberately tool-less (D19).
	if !s.advisor && len(spec.Tools) > 0 {
		host, err := newClaudeSubMCPHost()
		if err != nil {
			return s, fmt.Errorf("start claude_subscription mcp host: %w", err)
		}
		s.host = host
		host.setOnRecovered(s.audit.clearLost)
		if err := host.setTools(spec.Tools); err != nil {
			return s, fmt.Errorf("set initial tools: %w", err)
		}
		mcpFile, err := host.writeConfig(dir)
		if err != nil {
			return s, err
		}
		spawnOpts.MCPConfigFile = mcpFile
	}

	promptFile, err := claudeSubWritePrivateFile(dir, "system.md", spec.SystemPrompt)
	if err != nil {
		return s, err
	}
	spawnOpts.SystemPromptFile = promptFile

	// Observe pool shutdown before launching: a startup canceled between locate
	// and spawn must not start a process.
	if err := ctx.Err(); err != nil {
		return s, err
	}

	spawnCtx := claudeSubContextWithSessionKey(ctx, key)
	conn, err := p.spawn(spawnCtx, cli.Path, claudeSubArgs(spawnOpts), claudeSubSessionEnv(os.Environ(), p.opts.ToolOutputMaxBytes), p.opts.WorkDir)
	if err != nil {
		return s, fmt.Errorf("start claude CLI: %w", err)
	}
	s.conn = conn

	s.control = newClaudeSubControl(conn)
	s.queue = newClaudeSubQueue()
	s.stop = make(chan struct{})
	s.routerDone = make(chan struct{})
	s.overageAbort = make(chan struct{})
	go func() {
		defer close(s.routerDone)
		claudeSubRoute(conn.Events(), s.stop, s.control, s.queue, s.observeEvent)
	}()
	return s, nil
}

// beginPendingCall registers id with the session's MCP host (when it has one)
// and records the opaque handle for later resolution, returning the handle. It
// returns nil for a tool-less session or a closing host. The caller must hold
// the whole-call lock (acquire holds it for the whole call).
func (s *claudeSubSession) beginPendingCall(id string) *claudeSubCall {
	if s.host == nil {
		return nil
	}
	call := s.host.beginCall(id)
	if call == nil {
		return nil
	}
	s.pending = append(s.pending, claudeSubPendingCall{ID: id, Handle: call})
	return call
}

// lockCall takes the session's whole-call lock, waiting until it is free, the
// session is torn down, or ctx is canceled. takeLease and settleStartup call it,
// and every successful lockCall is paired with release (or unlockCall on the
// reservation-rollback paths).
func (s *claudeSubSession) lockCall(ctx context.Context) error {
	// Reject an already-canceled request deterministically before the select:
	// otherwise a canceled caller could win the ready call token below and take
	// a lease it must not have. A cancellation after a successful admission is
	// revocation-after-admission and is not retroactively invalidated.
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.call:
		return nil
	case <-s.gone:
		return errClaudeSubPoolClosed
	case <-ctx.Done():
		return ctx.Err()
	}
}

// unlockCall returns the whole-call lock.
func (s *claudeSubSession) unlockCall() {
	s.call <- struct{}{}
}

// exited reports whether the session's CLI process ended on its own: its event
// router has stopped while teardown has not begun. An exited session can never
// serve another call.
func (s *claudeSubSession) exited() bool {
	if s.routerDone == nil || s.isGone() {
		return false
	}
	select {
	case <-s.routerDone:
		return true
	default:
		return false
	}
}

// markUnsafe records that a cancelled delivery left events this process cannot
// attribute to a later call, so it can never serve one.
func (s *claudeSubSession) markUnsafe() {
	s.unsafe.Store(true)
}

// abandon marks the session unusable after a delivery was interrupted or stopped
// mid-turn, and records a pending replacement notice for its key. The notice
// survives this session, so the call that recovers the conversation reports the
// replacement even when the process is evicted, idle-reaped or its replacement
// startup fails first. A summary helper is exempt: it is ephemeral and holds no
// conversation.
func (s *claudeSubSession) abandon() {
	s.markUnsafe()
	if strings.HasSuffix(s.key, claudeSubSummarySuffix) {
		return
	}
	s.pool.noteReplacement(s.key)
}

// unsafeForReuse reports whether an earlier cancelled delivery left the process
// unable to prove which call its events belong to.
func (s *claudeSubSession) unsafeForReuse() bool {
	return s.unsafe.Load()
}

// retireIfUnsafe retires and releases the session, reporting whether it did,
// when a cancelled delivery left it unsafe for reuse. The caller holds the
// session's whole-call lease; once this returns true the lease is released and
// the session must not be used again. The next acquire under the same key starts
// a fresh process. No exit confirmation is needed here: the caller is the
// advisor or summary path, which never resumes a stored session, and the next
// acquire spawns a new process regardless.
func (s *claudeSubSession) retireIfUnsafe() bool {
	if !s.unsafeForReuse() {
		return false
	}
	s.pool.retireAndRelease(s.key, s)
	return true
}

// isGone reports whether teardown has begun, which marks the session terminal.
func (s *claudeSubSession) isGone() bool {
	select {
	case <-s.gone:
		return true
	default:
		return false
	}
}

var errClaudeSubPaidExtraUsage = errors.New("claude_subscription stopped because paid extra usage was detected")

// claudeSubOverageError returns the terminal error for an event that
// claudeSubEventIsOverage flagged. An unrecognised rate-limit status keeps its
// classifier error so the user sees why the turn stopped; real overage reports
// errClaudeSubPaidExtraUsage. The session fails closed either way.
func claudeSubOverageError(ev claudeSubEvent) error {
	if ev.Type == "rate_limit_event" {
		if info, ok := claudeSubEventRateLimitInfo(ev); ok {
			if _, _, err := claudeSubRateLimitVerdict(info); errors.Is(err, errClaudeSubUnrecognisedStatus) {
				return err
			}
		}
	}
	return errClaudeSubPaidExtraUsage
}

func (s *claudeSubSession) observeEvent(ev claudeSubEvent) {
	s.observeCLIResult(ev)
	if !claudeSubEventIsOverage(ev) {
		return
	}
	s.overageOnce.Do(func() {
		s.overageMu.Lock()
		s.overageErr = claudeSubOverageError(ev)
		close(s.overageAbort)
		s.overageMu.Unlock()
		// The overage error is already in overageErr. Close the pool in its own
		// goroutine so the router never blocks on shutdown, then report the close
		// result through the session's non-blocking cleanup reporter.
		go func() {
			s.reportOverageClose(s.pool.Close())
		}()
	})
}

// reportOverageClose forwards a late overage close result to the session's
// cleanup reporter, skipping a nil result or an unset reporter.
func (s *claudeSubSession) reportOverageClose(err error) {
	if err == nil || s.reportCleanup == nil {
		return
	}
	s.reportCleanup(err)
}

func (s *claudeSubSession) overage() error {
	s.overageMu.Lock()
	defer s.overageMu.Unlock()
	return s.overageErr
}

// close terminates the session once with a graceful teardown bounded by ctx. It
// is idempotent and safe to call concurrently.
func (s *claudeSubSession) close(ctx context.Context) error {
	return s.shutdown(ctx, false)
}

// forceClose is close with forced teardown: the CLI transport is ForceClosed so
// teardown fits the caller's deadline. Pool shutdown uses it so a parked call
// is interrupted instead of waited for.
func (s *claudeSubSession) forceClose(ctx context.Context) error {
	return s.shutdown(ctx, true)
}

// shutdown initiates the session's one-time teardown and returns its result.
// The single initiating caller runs teardown to completion under its own ctx
// (which the pool derives from its stored shutdown deadline once closing) and
// then publishes the job's durable result and signals completion together under
// the pool mutex; every later caller observes that result through the teardown
// job but waits only to its own ctx, returning an incomplete-teardown error if
// ctx expires first. No caller blocks behind a teardown already in progress, and
// that deadline-bounded wait is what lets pool shutdown return at its one
// absolute deadline even while an uncancelable teardown keeps running.
func (s *claudeSubSession) shutdown(ctx context.Context, force bool) error {
	if s.teardownStarted.CompareAndSwap(false, true) {
		// Register the in-progress teardown so final result assembly sees it as
		// unsettled while it runs, then run it bounded by the caller's ctx.
		s.pool.trackJob(s.teardownJob)
		s.teardownJob.finish(s.teardown(ctx, force))
		return s.teardownJob.err
	}
	return s.teardownJob.wait(ctx, errClaudeSubTeardownIncomplete)
}

func (s *claudeSubSession) teardown(ctx context.Context, force bool) error {
	// Waking every waiter first keeps a call parked on the whole-call lock from
	// outliving the teardown it is waiting behind.
	if s.gone != nil {
		close(s.gone)
	}
	if s.stop != nil {
		close(s.stop)
	}
	// Terminate the transport BEFORE joining the router and the control writer.
	// The router calls control.close, which joins the control writer, which may
	// be blocked in conn.Send; only terminating the transport releases that
	// Send. Doing the transport termination first keeps teardown bounded instead
	// of waiting a whole deadline for the writer to unblock. It needs no session
	// call lock, so a parked call is never a prerequisite to teardown.
	errs := s.stopSessionTransport(ctx, force)
	errs = append(errs, s.joinSessionJobs(ctx)...)
	s.procErr = errors.Join(errs...)
	if s.dir != "" && s.removeAll != nil {
		// os.RemoveAll cannot be canceled, so run the removal as a one-time async
		// job and wait for it only up to this teardown's deadline. If the deadline
		// expires first the removal keeps running and this reports it as incomplete
		// instead of falsely claiming the directory is gone.
		s.removeJob.start(func() error { return s.removeAll(s.dir) })
		if err := s.removeJob.wait(ctx, errClaudeSubDirCleanupIncomplete); err != nil {
			errs = append(errs, fmt.Errorf("remove claude_subscription session dir: %w", err))
		}
	}
	return errors.Join(errs...)
}

// stopSessionTransport terminates the session's transport under ctx. The caller
// runs it before joining the router and control writer: only terminating the
// transport releases a control writer blocked in conn.Send.
func (s *claudeSubSession) stopSessionTransport(ctx context.Context, force bool) []error {
	if s.conn == nil {
		return nil
	}
	var err error
	if force {
		err = s.conn.ForceClose(ctx)
	} else {
		err = s.conn.Close(ctx)
	}
	if err != nil {
		return []error{err}
	}
	return nil
}

// joinSessionJobs waits under ctx for the session's router, control writer and
// MCP host job, releasing any caller blocked on the event queue once the router
// has stopped. The caller must have stopped the transport first.
func (s *claudeSubSession) joinSessionJobs(ctx context.Context) []error {
	var errs []error
	if s.routerDone != nil && !claudeSubJoined(ctx, s.routerDone) {
		errs = append(errs, fmt.Errorf("stop claude_subscription router: %w", ctx.Err()))
	}
	if s.queue != nil {
		// Release any caller blocked on pop once the router has stopped.
		s.queue.close()
	}
	if s.control != nil && !claudeSubJoined(ctx, s.control.writerDone) {
		errs = append(errs, fmt.Errorf("stop claude_subscription control writer: %w", ctx.Err()))
	}
	if s.host != nil {
		// The host's Close has its own background grace and no context API, so
		// run it as the session's one-time host-close job and wait only to this
		// teardown's deadline. If the deadline expires first the job keeps
		// running: the session stays owned and this reports the teardown
		// incomplete rather than claiming the host was canceled.
		s.hostJob.start(func() error { return s.closeHost(s.host) })
		if err := s.hostJob.wait(ctx, errClaudeSubTeardownIncomplete); err != nil {
			errs = append(errs, fmt.Errorf("stop claude_subscription mcp host: %w", err))
		}
	}
	return errs
}
