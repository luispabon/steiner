package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/luispabon/steiner/internal/delegation"
)

// slowShutdownStep is the elapsed time from which a shutdown step also logs a
// warning, so a slow or hung exit names the step responsible.
var slowShutdownStep = time.Second

// shutdownStep is one named step of a teardown sequence.
type shutdownStep struct {
	name string
	fn   func()
}

// timeStep runs fn and logs its start and finish to the process slog (the
// steiner.slog writer installed by output.ConfigureLogger), warning when the
// step took at least slowShutdownStep. It returns the step's elapsed time.
func timeStep(name string, fn func()) time.Duration {
	start := time.Now()
	slog.Info("shutdown step start", "step", name)
	fn()
	elapsed := time.Since(start)
	slog.Info("shutdown step done", "step", name, "elapsed", elapsed)
	if elapsed >= slowShutdownStep {
		slog.Warn("slow shutdown step", "step", name, "elapsed", elapsed)
	}
	return elapsed
}

// shutdownRecorder times the steps of one teardown sequence and reports the
// sequence total and the slowest step once it finishes.
type shutdownRecorder struct {
	total    time.Duration
	slowest  string
	slowestD time.Duration
}

// run times one named step and folds its elapsed time into the totals.
func (r *shutdownRecorder) run(name string, fn func()) {
	elapsed := timeStep(name, fn)
	r.total += elapsed
	if elapsed > r.slowestD {
		r.slowest = name
		r.slowestD = elapsed
	}
}

// complete logs the sequence summary naming the slowest step.
func (r *shutdownRecorder) complete() {
	slog.Info("shutdown complete",
		"total", r.total,
		"slowest_step", r.slowest,
		"slowest_elapsed", r.slowestD,
	)
}

// closeRuntimeSteps returns the runtime teardown steps in the order they must
// run. Children stop before the resources they use (sandbox tmp dir, LSP, MCP)
// are torn down. Each nil guard lives inside its step so the step still names
// itself in the shutdown log when the resource was never created.
func closeRuntimeSteps(rt *cliRuntime) []shutdownStep {
	return []shutdownStep{
		{name: "shutdownDelegation", fn: func() {
			// Idempotent, so a prior interactive shutdown makes this a no-op.
			shutdownDelegation(context.Background(), rt, delegation.CancelCauseSystem)
		}},
		{name: "claudeSubPool", fn: func() {
			if rt.claudeSubPool != nil {
				emitCloseWarning(rt.events, "close claude_subscription pool", rt.claudeSubPool.Close())
			}
		}},
		{name: "quotaDrain", fn: func() {
			// Quota history is written on the service's own goroutine, so drain it
			// after the pool that observes usage has stopped, then stop the writer.
			if rt.quotaService != nil {
				drainCtx, cancel := context.WithTimeout(context.Background(), quotaDrainTimeout)
				emitCloseWarning(rt.events, "flush quota history", rt.quotaService.Drain(drainCtx))
				cancel()
				rt.quotaService.Close()
			}
		}},
		{name: "usageDrain", fn: func() {
			// Usage statistics are written on the recorder's own goroutine as well, so
			// flush queued deltas on the same teardown path, then stop the writer.
			if rt.usageRecorder != nil {
				drainCtx, cancel := context.WithTimeout(context.Background(), usageStatsDrainTimeout)
				emitCloseWarning(rt.events, "flush usage stats", rt.usageRecorder.Drain(drainCtx))
				cancel()
				rt.usageRecorder.Close()
			}
		}},
		{name: "imageStore", fn: func() {
			if rt.imageStore != nil {
				emitCloseWarning(rt.events, "close image store", rt.imageStore.Cleanup())
			}
		}},
		{name: "lsp", fn: func() {
			// Terminate language and MCP servers before the sandbox tmp dir is removed.
			if rt.lspManager != nil {
				emitCloseWarning(rt.events, "close lsp servers", rt.lspManager.Close())
			}
		}},
		{name: "mcp", fn: func() {
			if rt.mcpManager != nil {
				emitCloseWarning(rt.events, "close mcp servers", rt.mcpManager.Close())
			}
		}},
		{name: "sandbox", fn: func() {
			if rt.sandbox != nil {
				emitCloseWarning(rt.events, "sandbox tmp cleanup", rt.sandbox.Cleanup())
			}
		}},
		{name: "delegationLogger", fn: func() {
			if rt.delegationLogger != nil {
				emitCloseWarning(rt.events, "failed to close delegation logger", rt.delegationLogger.Close())
			}
		}},
		{name: "streamErrorLog", fn: func() {
			if rt.streamErrorLog != nil {
				emitCloseWarning(rt.events, "close stream error log", rt.streamErrorLog.Close())
			}
		}},
		{name: "diagnostics", fn: func() {
			// Closed after the two sinks that write through it, and via the runtime
			// rather than closeFn so it is released on the same path as the other
			// loggers. Nil-safe.
			emitCloseWarning(rt.events, "close diagnostics writer", rt.diagnostics.Close())
		}},
		{name: "closeFn", fn: func() {
			if rt.closeFn != nil {
				emitCloseWarning(rt.events, "failed to close runtime", rt.closeFn())
			}
		}},
	}
}
