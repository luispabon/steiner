package acp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
)

// errSessionClosing reports that the descriptor is closing or closed. A close
// that races an in-flight build also cancels the build with this cause, so
// bootstrap callers can separate a close race from caller cancellation.
var errSessionClosing = errors.New("session is closing")

// errBootstrapInitiatorCanceled marks a host build stopped because the
// initiating prompt cancelled its trust prompt, or session/cancel did. It is
// distinct from trust denial and factory failures, which followers propagate.
var errBootstrapInitiatorCanceled = errors.New("acp: bootstrap trust canceled by initiator")

var errClientUnavailable = errors.New("acp: client connection is unavailable")

// unavailableClient stands in for a missing client connection so trust
// resolution fails cleanly when it needs a prompt instead of dereferencing nil.
type unavailableClient struct{}

func (unavailableClient) SessionUpdate(context.Context, sdk.SessionNotification) error {
	return errClientUnavailable
}

func (unavailableClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return sdk.RequestPermissionResponse{}, errClientUnavailable
}

func (unavailableClient) ReadTextFile(context.Context, sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	return sdk.ReadTextFileResponse{}, errClientUnavailable
}

func (unavailableClient) WriteTextFile(context.Context, sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	return sdk.WriteTextFileResponse{}, errClientUnavailable
}

// sessionHostBuild is one in-flight lazy host build. The caller that installed
// it is the leader; concurrent callers wait on done and read the shared outcome
// after it closes. The build goroutine writes host and err under acpSession.mu
// before closing done. cancel stops the session-owned build lifetime on close
// or failure; cancelTrust stops only an active trust prompt and is guarded by
// acpSession.mu.
type sessionHostBuild struct {
	done        chan struct{}
	cancel      context.CancelCauseFunc
	cancelTrust context.CancelCauseFunc
	host        SessionHost
	err         error
}

// ensureHost lazily builds and returns the session host, single-flight across
// concurrent callers. ctx is the initiating prompt request context; hostCtx is
// the connection-scoped lifetime that outlives prompt requests. It holds
// acpSession.mu only to inspect or install the in-flight build; trust
// resolution, client calls, factory Build, waits, and cleanup run without any
// descriptor lock.
//
// Trust runs on a context derived from ctx and linked to the build cancel, so
// initiator cancellation, session/cancel, or close aborts a pending prompt;
// the linkage is released before Build, which runs in a session-owned goroutine
// on a child of hostCtx. A follower waits on the shared build but cancels its
// own wait without cancelling the leader, and retries only when the initiating
// trust was cancelled. A successful build publishes the non-nil host once and
// later callers reuse it. A failed build clears the in-flight state so a later
// call can retry. A completed trust decision from a successful or declined
// prompt is cached before Build so retries after a Build failure do not prompt
// again; infrastructure failures and cancelled trust calls are not cached.
//
// A close that races bootstrap cancels the in-flight build and waits for the
// builder and any partial host to retire before releasing the descriptor; a
// built host is never published for a closing descriptor. The returned error
// preserves errSessionClosing (including a close-cancelled build) and context
// cancellation, and maps every other failure through bootstrapRPCError so the
// prompt RPC can return it unchanged.
func (s *acpSession) ensureHost(ctx, hostCtx context.Context, opts ServerOptions, client clientConn, events output.EventSink) (SessionHost, error) {
	if hostCtx == nil {
		hostCtx = context.Background()
	}
	for {
		if err := contextCauseError(ctx, "bootstrap session host"); err != nil {
			return nil, bootstrapRPCError(err)
		}

		s.mu.Lock()
		if s.closing != nil {
			s.mu.Unlock()
			return nil, errSessionClosing
		}
		if s.host != nil {
			host := s.host
			s.mu.Unlock()
			return host, nil
		}
		if build := s.build; build != nil {
			s.mu.Unlock()
			host, err := waitForSessionHost(ctx, build)
			if err == nil {
				return host, nil
			}
			if errors.Is(err, errBootstrapInitiatorCanceled) {
				continue
			}
			return nil, err
		}
		buildCtx, buildCancel := context.WithCancelCause(hostCtx)
		trustCtx, trustCancel := context.WithCancelCause(ctx)
		stopTrustLink := context.AfterFunc(buildCtx, func() { trustCancel(context.Cause(buildCtx)) })
		if cause := context.Cause(buildCtx); cause != nil {
			trustCancel(cause)
		}
		build := &sessionHostBuild{
			done:        make(chan struct{}),
			cancel:      buildCancel,
			cancelTrust: trustCancel,
		}
		s.build = build
		s.mu.Unlock()

		go s.runHostBuild(buildCtx, trustCtx, stopTrustLink, opts, client, events, build)

		host, err := waitForSessionHost(ctx, build)
		if err == nil {
			return host, nil
		}
		if errors.Is(err, errBootstrapInitiatorCanceled) {
			return nil, bootstrapTrustCanceledError(ctx)
		}
		return nil, err
	}
}

func waitForSessionHost(ctx context.Context, build *sessionHostBuild) (SessionHost, error) {
	select {
	case <-build.done:
		if errors.Is(build.err, errBootstrapInitiatorCanceled) {
			return nil, build.err
		}
		if build.err != nil {
			return nil, mapBootstrapError(build.err)
		}
		if build.host == nil {
			return nil, mapBootstrapError(errors.New("acp: session host build completed without a host"))
		}
		return build.host, nil
	case <-ctx.Done():
		return nil, bootstrapRPCError(contextCauseError(ctx, "wait for session host"))
	}
}

func bootstrapTrustCanceledError(ctx context.Context) error {
	if err := contextCauseError(ctx, "bootstrap session host"); err != nil {
		return bootstrapRPCError(err)
	}
	return bootstrapRPCError(fmt.Errorf("bootstrap session host: %w", context.Canceled))
}

func (s *acpSession) runHostBuild(buildCtx, trustCtx context.Context, stopTrustLink func() bool, opts ServerOptions, client clientConn, events output.EventSink, build *sessionHostBuild) {
	trustReleased := false
	releaseTrust := func() {
		if trustReleased {
			return
		}
		trustReleased = true
		if stopTrustLink != nil {
			stopTrustLink()
		}
		s.mu.Lock()
		cancel := build.cancelTrust
		build.cancelTrust = nil
		s.mu.Unlock()
		if cancel != nil {
			cancel(context.Canceled)
		}
	}
	defer releaseTrust()

	if opts.Factory == nil {
		releaseTrust()
		s.failedHostBuild(build, errors.New("acp: session factory is not configured"))
		return
	}
	if client == nil {
		client = unavailableClient{}
	}
	trust, cached := s.cachedBootstrapTrust()
	if !cached {
		resolved, err := resolveBootstrapTrust(trustCtx, s, opts, client)
		if err != nil {
			trustCause := context.Cause(trustCtx)
			buildCause := context.Cause(buildCtx)
			releaseTrust()
			s.failedHostBuild(build, s.stopFromTrustError(err, trustCause, buildCause))
			return
		}
		releaseTrust()
		s.cacheBootstrapTrust(resolved)
		trust = resolved
	} else {
		releaseTrust()
	}
	spec, err := s.sessionSpec(trust, events, client)
	if err != nil {
		s.failedHostBuild(build, s.normalizeBuildStop(fmt.Errorf("build session spec: %w", err)))
		return
	}
	if err := s.hostBuildBlocked(buildCtx); err != nil {
		s.failedHostBuild(build, err)
		return
	}

	host, err := opts.Factory.Build(buildCtx, spec)
	if err != nil {
		if host != nil {
			err = s.retireUnpublishedHost(host, err)
		}
		s.failedHostBuild(build, s.normalizeBuildStop(err))
		return
	}
	if host == nil {
		err := s.normalizeBuildStop(errors.New("acp: session factory returned nil host"))
		s.failedHostBuild(build, err)
		return
	}
	s.publishHostBuild(buildCtx, build, host)
}

func (s *acpSession) stopFromTrustError(err, trustCause, buildCause error) error {
	if errors.Is(err, errSessionClosing) || buildCause != nil {
		return s.normalizeBuildStop(err)
	}
	s.mu.Lock()
	closing := s.closing != nil
	s.mu.Unlock()
	if closing {
		return s.normalizeBuildStop(err)
	}
	if trustCause != nil && errors.Is(err, trustCause) {
		return fmt.Errorf("%w: %w", errBootstrapInitiatorCanceled, err)
	}
	return s.normalizeBuildStop(err)
}

// hostBuildBlocked checks closure and cancellation immediately before factory
// Build so neither a closed descriptor nor an already-cancelled caller starts a
// build.
func (s *acpSession) hostBuildBlocked(ctx context.Context) error {
	if err := contextCauseError(ctx, "build session host"); err != nil {
		return s.normalizeBuildStop(err)
	}
	s.mu.Lock()
	closing := s.closing != nil
	s.mu.Unlock()
	if closing {
		return errSessionClosing
	}
	return nil
}

// publishHostBuild applies any pending descriptor title before publishing the
// host. SetSessionTitle updates the descriptor title under the same mutex, so
// either this loop observes the new title before publishing or the later
// SetSessionTitle sees the published host and renames it itself. That ordering
// keeps a stale pending title from overriding a newer rename.
func (s *acpSession) publishHostBuild(ctx context.Context, build *sessionHostBuild, host SessionHost) {
	for {
		s.mu.Lock()
		if s.closing != nil {
			s.mu.Unlock()
			s.abortHostBuild(build, host, errSessionClosing)
			return
		}
		title := s.title
		version := s.titleVersion
		s.mu.Unlock()

		if err := contextCauseError(ctx, "build session host"); err != nil {
			s.abortHostBuild(build, host, s.normalizeBuildStop(err))
			return
		}
		if title != "" {
			if live := host.Session(); live != nil {
				if err := live.Handle(ctx, interactive.RenameSession{Title: title}); err != nil {
					err = fmt.Errorf("apply session title: %w", err)
					s.abortHostBuild(build, host, s.normalizeBuildStop(err))
					return
				}
			}
		}

		coord := s.configCoordinator()
		coord.mu.Lock()
		s.mu.Lock()
		if s.closing != nil {
			s.mu.Unlock()
			coord.mu.Unlock()
			s.abortHostBuild(build, host, errSessionClosing)
			return
		}
		if s.titleVersion != version {
			s.mu.Unlock()
			coord.mu.Unlock()
			continue
		}
		if err := contextCauseError(ctx, "build session host"); err != nil {
			s.mu.Unlock()
			coord.mu.Unlock()
			s.abortHostBuild(build, host, s.normalizeBuildStop(err))
			return
		}
		s.host = host
		s.hostCancel = build.cancel
		if s.build == build {
			s.build = nil
		}
		proto := s.proto
		build.host = host
		build.err = nil
		s.mu.Unlock()
		dropped, applyErr := s.applyPendingConfigOptions(ctx, coord, host, func(updates []sdk.SessionUpdate) error {
			if proto != nil {
				proto.enqueueUpdates(updates)
			}
			return nil
		})
		coord.mu.Unlock()
		logPendingConfigOptions(proto, s.id, dropped, applyErr)
		if proto != nil {
			proto.publishHost(host)
		}
		close(build.done)
		return
	}
}

// logPendingConfigOptions reports pending config option replay failures and
// selections dropped because the host no longer offers them. It uses the
// session logger when a protocol session exists and the process default
// otherwise.
func logPendingConfigOptions(proto *sessionProtocol, sessionID string, dropped []sdk.SessionConfigId, err error) {
	warn := slog.Warn
	if proto != nil {
		warn = proto.logger.Warn
	}
	if err != nil {
		warn("acp apply pending config options failed", "session_id", sessionID, "error", err)
	}
	if len(dropped) > 0 {
		warn("acp dropped pending config options", "session_id", sessionID, "option_ids", dropped)
	}
}

// abortHostBuild retires a host that must not be published and only then
// signals build completion, so close waits for both the builder and the
// partial host.
func (s *acpSession) abortHostBuild(build *sessionHostBuild, host SessionHost, cause error) {
	cause = s.normalizeBuildStop(cause)
	if host != nil {
		cause = s.retireUnpublishedHost(host, cause)
	}
	s.failHostBuild(build, cause)
}

func (s *acpSession) failedHostBuild(build *sessionHostBuild, err error) {
	s.failHostBuild(build, err)
}

func (s *acpSession) retireUnpublishedHost(host SessionHost, cause error) error {
	cleanupCtx, cancel := sessionCleanupContext(context.Background())
	closeErr := host.Close(cleanupCtx)
	cancel()
	if closeErr != nil {
		return errors.Join(cause, fmt.Errorf("close partial session host: %w", closeErr))
	}
	return cause
}

func (s *acpSession) failHostBuild(build *sessionHostBuild, err error) {
	s.mu.Lock()
	if s.build == build {
		s.build = nil
	}
	build.cancelTrust = nil
	build.host = nil
	build.err = err
	s.mu.Unlock()
	build.cancel(err)
	close(build.done)
}

// cancelBootstrapTrust cancels only the trust prompt of an in-flight lazy host
// build. It leaves an in-progress build and any published host running, so
// session/cancel can abort a pending trust prompt without ending the session.
func (s *acpSession) cancelBootstrapTrust() {
	s.mu.Lock()
	build := s.build
	var cancel context.CancelCauseFunc
	if build != nil {
		cancel = build.cancelTrust
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel(context.Canceled)
	}
}

// normalizeBuildStop reports a plain close race when closure is underway even
// if the build context was cancelled by its caller first.
func (s *acpSession) normalizeBuildStop(err error) error {
	if errors.Is(err, errSessionClosing) {
		return err
	}
	s.mu.Lock()
	closing := s.closing != nil
	s.mu.Unlock()
	if closing {
		return fmt.Errorf("%w: %w", errSessionClosing, err)
	}
	return err
}

func (s *acpSession) sessionSpec(trust config.ProjectTrust, events output.EventSink, client clientConn) (SessionSpec, error) {
	toolEnvOptions, err := s.toolEnvOptions(events, client)
	if err != nil {
		return SessionSpec{}, err
	}
	return SessionSpec{
		ProjectRoot:     s.cwd,
		ExtraRoots:      slices.Clone(s.extraRoots),
		MCPServers:      cloneMCPServers(s.mcpServers),
		ConfigTrust:     trust,
		ToolEnvOptions:  toolEnvOptions,
		Events:          events,
		ThreadID:        s.id,
		ResumeSessionID: s.resumeSessionID(),
	}, nil
}

func cloneMCPServers(in map[string]config.MCPServerConfig) map[string]config.MCPServerConfig {
	if in == nil {
		return nil
	}
	out := make(map[string]config.MCPServerConfig, len(in))
	for name, srv := range in {
		srv.Args = slices.Clone(srv.Args)
		srv.Env = maps.Clone(srv.Env)
		srv.Headers = maps.Clone(srv.Headers)
		srv.AllowedTools = slices.Clone(srv.AllowedTools)
		srv.BlockedTools = slices.Clone(srv.BlockedTools)
		srv.SubAgents = slices.Clone(srv.SubAgents)
		out[name] = srv
	}
	return out
}

func (s *acpSession) cachedBootstrapTrust() (config.ProjectTrust, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.trust, s.trustSet
}

func (s *acpSession) cacheBootstrapTrust(trust config.ProjectTrust) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trust = trust
	s.trustSet = true
}

func mapBootstrapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errSessionClosing) {
		return err
	}
	return bootstrapRPCError(err)
}
