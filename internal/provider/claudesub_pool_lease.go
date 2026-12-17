package provider

import (
	"context"
	"errors"
)

// isRunning reports whether the pool still accepts calls. Callers use it to
// avoid authorizing work through pool shutdown.
func (p *ClaudeSubscriptionPool) isRunning() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state == claudeSubPoolRunning
}

// acquire returns the session for key, starting it from spec on first use. The
// returned session is locked (its whole-call lock is held) for the whole call,
// so later code must call release when the call ends. acquire blocks on the
// session lock while another call on the same key runs; the wait is
// cancellation-aware and observes pool shutdown.
//
// Close coordination: acquire fails once Close has begun, and a startup is
// registered under the pool mutex before it locates or spawns, so Close can
// cancel it and wait for it to settle. Every reservation is counted under the
// pool mutex before the whole-call lock is taken, so a call blocked on another
// call is still counted and the reaper never selects it.
func (p *ClaudeSubscriptionPool) acquire(ctx context.Context, key string, spec claudeSubStartSpec) (*claudeSubSession, error) {
	p.mu.Lock()
	if p.state != claudeSubPoolRunning {
		p.mu.Unlock()
		return nil, errClaudeSubPoolClosed
	}
	// Admission is decided under the pool mutex: an already-canceled request is
	// rejected here, before any session is returned or published, so it can
	// neither receive a lease nor race a ready call token.
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	if s, ok := p.sessions[key]; ok {
		if !s.exited() {
			s.active++
			p.active++
			p.mu.Unlock()
			lease, err := p.takeLease(ctx, s)
			if errors.Is(err, errClaudeSubSessionRetired) {
				return p.acquire(ctx, key, spec)
			}
			return lease, err
		}
		// Evict the exited process, then retry so this call starts a fresh one. The
		// caller's spawn spec decides whether it resumes or reseeds (D3). The
		// eviction teardown is registered as an in-flight startup so Close waits for
		// it like any other startup.
		st := p.evictLocked(key, s)
		p.mu.Unlock()
		p.finishEviction(st, s, p.closeSession(s))
		return p.acquire(ctx, key, spec)
	}

	// Register the startup under the pool mutex BEFORE locating or spawning, so
	// Close can wait for it. The startup context is canceled by pool shutdown
	// (it derives from p.ctx) or by the caller (AfterFunc), so production
	// locate and spawn observe cancellation.
	startupCtx, cancelStartup := context.WithCancel(p.ctx)
	stopCaller := context.AfterFunc(ctx, cancelStartup)
	st := &claudeSubStartup{
		stop: func() { stopCaller(); cancelStartup() },
		done: make(chan struct{}),
	}
	p.startups[st] = struct{}{}
	p.mu.Unlock()

	cli, err := p.locateCLI(startupCtx)
	if err == nil {
		err = startupCtx.Err()
	}
	var s *claudeSubSession
	if err == nil {
		s, err = startClaudeSubSession(startupCtx, p, key, spec, cli)
	}
	if err != nil {
		// The startup context is canceled by pool shutdown or by the caller.
		// Only pool shutdown must surface as the closed error; a transient
		// caller cancellation must not masquerade as shutdown. Join rather than
		// replace so a cleanup failure already attached to the start error is
		// never lost.
		if cancelErr := p.startupCanceledErr(ctx); cancelErr != nil {
			err = errors.Join(cancelErr, err)
		}
	}
	lease, err := p.settleStartup(ctx, st, key, s, err)
	if errors.Is(err, errClaudeSubSessionRetired) {
		return p.acquire(ctx, key, spec)
	}
	return lease, err
}

// acquireLive returns the running session for key with its whole-call lock
// held, or nil with no error when none runs. It never starts a process, so a
// caller can inspect the live record before it decides how to answer. The caller
// releases a non-nil session.
func (p *ClaudeSubscriptionPool) acquireLive(ctx context.Context, key string) (*claudeSubSession, error) {
	p.mu.Lock()
	if p.state != claudeSubPoolRunning {
		p.mu.Unlock()
		return nil, errClaudeSubPoolClosed
	}
	if err := ctx.Err(); err != nil {
		p.mu.Unlock()
		return nil, err
	}
	s, ok := p.sessions[key]
	if !ok || s.exited() {
		p.mu.Unlock()
		return nil, nil
	}
	s.active++
	p.active++
	p.mu.Unlock()
	lease, err := p.takeLease(ctx, s)
	if errors.Is(err, errClaudeSubSessionRetired) {
		// Retired while this call waited: no live session runs under key now.
		return nil, nil
	}
	return lease, err
}

// takeLease finishes an acquisition whose reservation (active counters) was
// already taken under the pool mutex. It takes the session's whole-call lock in
// a cancellation-aware way, then under the pool mutex rechecks that the pool is
// still running and the session is not being torn down. That recheck is the
// acquisition's only linearization point: once it passes, the session is
// returned as an exclusive whole-call serialization lease. Because Close never
// waits for active leases, shutdown may revoke the lease by force-closing the
// session immediately after the recheck, before the caller resumes; the lease
// therefore never promises transport liveness. On any failure it drops the
// reservation and returns the error from leaseFailure.
func (p *ClaudeSubscriptionPool) takeLease(ctx context.Context, s *claudeSubSession) (*claudeSubSession, error) {
	if err := s.lockCall(ctx); err == nil {
		p.mu.Lock()
		// The final admission recheck is the acquisition's linearization point: a
		// request canceled before it (even after winning the call token) is rejected,
		// so cancellation exactly before admission never yields a lease. A
		// cancellation after this point is revocation-after-admission and allowed.
		if p.state == claudeSubPoolRunning && !s.isGone() && ctx.Err() == nil {
			p.mu.Unlock()
			return s, nil
		}
		p.mu.Unlock()
		s.unlockCall()
	}
	p.dropReservation(s)
	return nil, p.leaseFailure(ctx, s)
}

// leaseFailure returns the error for a lease that did not take. A canceled
// caller gets its own error. A session retired while the pool still runs yields
// errClaudeSubSessionRetired, so the caller takes a successor. Any other failure
// means the pool is closing.
func (p *ClaudeSubscriptionPool) leaseFailure(ctx context.Context, s *claudeSubSession) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.mu.Lock()
	running := p.state == claudeSubPoolRunning
	p.mu.Unlock()
	if running && s.isGone() {
		return errClaudeSubSessionRetired
	}
	return errClaudeSubPoolClosed
}
