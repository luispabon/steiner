package provider

import (
	"context"
	"errors"
	"time"
)

// locateCLI locates and caches the claude CLI once for the pool's life. The
// lookup runs as the pool's single shared tracked job under the pool lifetime
// context, started by the first caller, so it is a single lookup shared by every
// acquire and the result (success or failure) is cached for the pool's life. A
// caller that cancels while waiting stops waiting and returns its own
// cancellation WITHOUT cancelling the shared lookup or caching its outcome, so a
// transient caller cancellation never poisons the cache; only pool shutdown
// cancels the lookup, and shutdown awaits the job to the stored deadline.
func (p *ClaudeSubscriptionPool) locateCLI(ctx context.Context) (claudeSubCLI, error) {
	p.mu.Lock()
	if p.state == claudeSubPoolRunning && p.cliNeedsRetry && p.cliJob.started {
		select {
		case <-p.cliJob.done:
			p.cliJob = p.newTrackedJob()
			p.cli = claudeSubCLI{}
			p.cliErr = nil
			p.cliNeedsRetry = false
		default:
		}
	}
	job := p.cliJob
	p.mu.Unlock()

	job.start(func() error {
		cli, err := locateClaudeSubCLI(p.ctx, p.lookPath, p.run)
		p.mu.Lock()
		job.cli = cli
		p.cli, p.cliErr = cli, err
		if errors.Is(err, errClaudeSubSignedOut) {
			p.cliNeedsRetry = true
		}
		p.mu.Unlock()
		return err
	})
	select {
	case <-job.done:
	case <-ctx.Done():
		return claudeSubCLI{}, ctx.Err()
	}
	return job.cli, job.err
}

// confirmAuthFresh checks auth status without consulting the cached locator job.
// It is used only after a fresh usage process also reports an unconfirmable
// state, and therefore cannot turn a usage refusal into authorization. The
// check is a pool-owned single-flight job: callers can stop waiting, but the
// bounded operation remains tracked until it finishes or pool shutdown cancels
// it.
var claudeSubFreshAuthTimeout = 8 * time.Second

func (p *ClaudeSubscriptionPool) confirmAuthFresh(ctx context.Context) error {
	p.mu.Lock()
	if p.state != claudeSubPoolRunning {
		p.mu.Unlock()
		return errClaudeSubPoolClosed
	}
	cli, cliErr := p.cli, p.cliErr
	if cliErr != nil {
		p.mu.Unlock()
		return cliErr
	}
	if cli.Path == "" {
		p.mu.Unlock()
		return errors.New("claude CLI path is unavailable for fresh auth status")
	}
	job := p.authJob
	if job == nil || (job.started && claudeSubJobDone(job)) {
		job = p.newTrackedJob()
		p.authJob = job
	}
	job.startLocked(func() error {
		authCtx, cancel := context.WithTimeout(p.ctx, claudeSubFreshAuthTimeout)
		defer cancel()
		out, err := p.run(authCtx, cli.Path, "auth", "status")
		if p.ctx.Err() != nil {
			return errClaudeSubPoolClosed
		}
		if authCtxErr := authCtx.Err(); authCtxErr != nil {
			return authCtxErr
		}
		return claudeSubFreshAuthStatus(out, err)
	})
	p.mu.Unlock()
	select {
	case <-job.done:
		if err := ctx.Err(); err != nil {
			return err
		}
		p.mu.Lock()
		closed := p.state != claudeSubPoolRunning
		err := job.err
		p.mu.Unlock()
		if closed {
			return errClaudeSubPoolClosed
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-p.ctx.Done():
		return errClaudeSubPoolClosed
	}
}

func claudeSubJobDone(job *claudeSubJob) bool {
	select {
	case <-job.done:
		return true
	default:
		return false
	}
}

// retryCLILookup marks a signed-out cached locator for one synchronized retry.
// The next acquire replaces the completed tracked job; it never closes or
// mutates a job that another caller may still be waiting on.
func (p *ClaudeSubscriptionPool) retryCLILookup() {
	p.mu.Lock()
	p.cliNeedsRetry = true
	p.mu.Unlock()
}
