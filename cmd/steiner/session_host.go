package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/provider"
)

// sessionHost owns one headless interactive session: a runtime built from
// runtimeOptions, its interactive.Session, and the wired runner, with no TUI.
// Integrations create one host per session and release it with Close.
type sessionHost struct {
	rt   *cliRuntime
	sess *interactive.Session

	closeOnce sync.Once
}

// buildSessionHost composes a headless session for an arbitrary root. It uses
// a private Cobra command with discarded stdio so the host writes to no process
// stream except a caller-injected runtimeOptions.MCPNoticeWriter, copies flags
// with exec-stream selection off, and supplies a no-op event sink when the
// caller did not inject one.
func buildSessionHost(ctx context.Context, flags *cliFlags, opts runtimeOptions) (*sessionHost, error) {
	if flags == nil {
		flags = &cliFlags{}
	}
	flagsCopy := *flags
	// The host owns no terminal output; an exec event stream would write to it.
	flagsCopy.exec = false
	if opts.Events == nil {
		opts.Events = evt.NoopSink{}
	}

	cmd := &cobra.Command{Use: "session-host"}
	cmd.SetContext(ctx)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)

	rt, err := buildRuntimeFromOptions(ctx, cmd, &flagsCopy, opts)
	if err != nil {
		return nil, err
	}
	sess, err := buildInteractiveSession(rt)
	if err != nil {
		closeRuntimeAndLog(&rt)
		return nil, err
	}
	rt = buildInteractiveRuntime(rt, sess)
	host := &sessionHost{rt: &rt, sess: sess}
	host.rt.worktreeCleanup = interactiveWorktreeCleanupPlan(host.rt.projectRoot, host.rt.currentDelegationSupervisor)
	wireInteractiveRunner(*host.rt, sess)
	if rt.resumeSessionID != "" {
		if err := sess.LoadSessionByID(ctx, rt.resumeSessionID); err != nil {
			// The restore failure is the error the caller needs; Close is best effort.
			_ = host.Close(ctx)
			return nil, err
		}
	}
	return host, nil
}

// Session returns the host's interactive session.
func (h *sessionHost) Session() *interactive.Session {
	if h == nil {
		return nil
	}
	return h.sess
}

// ModelChoices returns configured and discovered model choices for the
// session's active model.
func (h *sessionHost) ModelChoices() []modelcatalog.ModelChoice {
	if h == nil || h.rt == nil || h.rt.modelCatalog == nil {
		return nil
	}
	activeRef := ""
	if h.sess != nil {
		activeRef = h.sess.CurrentModelAlias()
	}
	return h.rt.modelCatalog.Choices(modelcatalog.CatalogConfigCopy(&h.rt.cfg), activeRef)
}

// ResolveModel resolves alias against the runtime's configuration.
func (h *sessionHost) ResolveModel(alias string) (provider.ResolvedModel, error) {
	if h == nil || h.rt == nil {
		return provider.ResolvedModel{}, errors.New("session host is not initialized")
	}
	return h.rt.resolveModel(alias)
}

// Close runs the shared session quit sequence once, in order. It is safe to
// call concurrently and repeatedly; teardown warnings reach the host's event
// sink. Caller context values are used for cleanup while cancellation is
// ignored so final persistence is not skipped.
func (h *sessionHost) Close(ctx context.Context) error {
	if h == nil {
		return nil
	}
	h.closeOnce.Do(func() {
		runQuitSequence(sessionQuitSequence(ctx, h.sess, h.rt, nil, nil))
		closeRuntimeLog(h.rt)
	})
	return nil
}
