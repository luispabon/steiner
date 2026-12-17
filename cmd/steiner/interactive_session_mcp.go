package main

import (
	"context"
	"errors"
	"sync"
)

// mcpInitOnce runs the MCP wait and registry re-registration once. The tool
// registry is not thread-safe, so wait serializes its callers and the
// initialization completes before any agent turn or compaction touches the
// registry.
type mcpInitOnce struct {
	mu sync.Mutex
	// running is set while one caller executes the attempt. Waiters block on
	// changed instead of on mu, so a queued caller can abandon the wait when
	// its own context ends.
	running bool
	done    bool
	err     error
	changed chan struct{}
	// attempt replaces the MCP wait and registration in tests; production
	// leaves it nil. It runs at most once at a time, like run itself.
	attempt func(context.Context, cliRuntime) error
}

// wait runs the initialization unless it already succeeded. Only one caller
// executes an attempt at a time; the others wait for it to finish and retry
// only if it was cancelled. A cancelled attempt is not final, so a run or
// compaction cancelled while MCP servers are still connecting does not disable
// later requests. Any other error is final and is reported to every later
// caller, because the manager's server set has resolved. A queued caller that
// is cancelled returns its own context error promptly, without waiting for the
// running attempt.
func (i *mcpInitOnce) wait(ctx context.Context, rt cliRuntime) error {
	for {
		i.mu.Lock()
		if i.done {
			err := i.err
			i.mu.Unlock()
			return err
		}
		if !i.running {
			i.running = true
			changed := make(chan struct{})
			i.changed = changed
			i.mu.Unlock()

			err := i.run(ctx, rt)

			i.mu.Lock()
			i.running = false
			if err == nil {
				i.done = true
			} else if !isContextEnd(err) {
				i.done = true
				i.err = err
			}
			close(changed)
			i.mu.Unlock()
			return err
		}
		changed := i.changed
		i.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// isContextEnd reports whether err is a cancelled or expired context rather
// than an initialization failure.
func isContextEnd(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// run executes WaitInit, registers the connected tool defs in place, and arms
// the MCP state producer. A failed or cancelled wait returns before registering
// or arming anything. Only the caller holding the running slot reaches it, so
// the registry is never mutated concurrently.
func (i *mcpInitOnce) run(ctx context.Context, rt cliRuntime) error {
	if i.attempt != nil {
		return i.attempt(ctx, rt)
	}
	if rt.mcpManager != nil {
		if err := rt.mcpManager.WaitInit(ctx); err != nil {
			return err
		}
		// Register in place: Registry.Register overwrites by name, so a
		// server that already connected before the interactive registry
		// was built is replaced and the rest are added, leaving one def
		// per tool. The replayed defs carry the session approver because
		// UpdateApprover ran before the first registry build.
		for _, def := range rt.mcpManager.ToolDefs() {
			rt.registry.Register(def)
		}
	}
	if rt.mcpState != nil {
		rt.mcpState.arm()
	}
	return nil
}

// waitMCPInit runs the MCP wait and registry re-registration, blocking until it
// finishes. The tool registry is not thread-safe, so every path that reads or
// rebuilds it calls this first. A cancellation of the caller's context abandons
// its attempt without blocking a later caller from retrying.
func (r sessionRunner) waitMCPInit(ctx context.Context) error {
	if r.mcpInit == nil {
		return nil
	}
	return r.mcpInit.wait(ctx, r.runner.runtime)
}
