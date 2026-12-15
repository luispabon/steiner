package acp

import (
	"context"
	"errors"
	"fmt"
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
// after it closes. The leader writes host and err under acpSession.mu before
// closing done. cancel stops the leader's build work when the descriptor closes.
type sessionHostBuild struct {
	done   chan struct{}
	cancel context.CancelCauseFunc
	host   SessionHost
	err    error
}

// ensureHost lazily builds and returns the session host, single-flight across
// concurrent callers. It holds acpSession.mu only to inspect or install the
// in-flight build; trust resolution, client calls, factory Build, waits, and
// cleanup run without any descriptor lock.
//
// A follower waits on the shared build but cancels its own wait without
// cancelling the leader. A successful build publishes the non-nil host once and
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
func (s *acpSession) ensureHost(ctx context.Context, opts ServerOptions, client clientConn, events output.EventSink) (SessionHost, error) {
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
		return waitForSessionHost(ctx, build)
	}
	buildCtx, cancel := context.WithCancelCause(ctx)
	build := &sessionHostBuild{done: make(chan struct{}), cancel: cancel}
	s.build = build
	s.mu.Unlock()
	defer cancel(nil)

	host, err := s.runHostBuild(buildCtx, opts, client, events, build)
	if err != nil {
		return nil, mapBootstrapError(err)
	}
	return host, nil
}

func waitForSessionHost(ctx context.Context, build *sessionHostBuild) (SessionHost, error) {
	select {
	case <-build.done:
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

func (s *acpSession) runHostBuild(ctx context.Context, opts ServerOptions, client clientConn, events output.EventSink, build *sessionHostBuild) (SessionHost, error) {
	if opts.Factory == nil {
		return nil, s.failedHostBuild(build, errors.New("acp: session factory is not configured"))
	}
	if client == nil {
		client = unavailableClient{}
	}
	trust, cached := s.cachedBootstrapTrust()
	if !cached {
		resolved, err := resolveBootstrapTrust(ctx, s, opts, client)
		if err != nil {
			return nil, s.failedHostBuild(build, s.normalizeBuildStop(err))
		}
		s.cacheBootstrapTrust(resolved)
		trust = resolved
	}
	spec := s.sessionSpec(trust, events)
	if err := s.hostBuildBlocked(ctx); err != nil {
		return nil, s.failedHostBuild(build, err)
	}

	host, err := opts.Factory.Build(ctx, spec)
	if err != nil {
		if host != nil {
			err = s.retireUnpublishedHost(host, err)
		}
		return nil, s.failedHostBuild(build, s.normalizeBuildStop(err))
	}
	if host == nil {
		err := s.normalizeBuildStop(errors.New("acp: session factory returned nil host"))
		return nil, s.failedHostBuild(build, err)
	}
	return s.publishHostBuild(ctx, build, host)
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
func (s *acpSession) publishHostBuild(ctx context.Context, build *sessionHostBuild, host SessionHost) (SessionHost, error) {
	for {
		s.mu.Lock()
		if s.closing != nil {
			s.mu.Unlock()
			return s.abortHostBuild(build, host, errSessionClosing)
		}
		title := s.title
		version := s.titleVersion
		s.mu.Unlock()

		if err := contextCauseError(ctx, "build session host"); err != nil {
			return s.abortHostBuild(build, host, s.normalizeBuildStop(err))
		}
		if title != "" {
			if live := host.Session(); live != nil {
				if err := live.Handle(ctx, interactive.RenameSession{Title: title}); err != nil {
					err = fmt.Errorf("apply session title: %w", err)
					return s.abortHostBuild(build, host, s.normalizeBuildStop(err))
				}
			}
		}

		s.mu.Lock()
		if s.closing != nil {
			s.mu.Unlock()
			return s.abortHostBuild(build, host, errSessionClosing)
		}
		if s.titleVersion != version {
			s.mu.Unlock()
			continue
		}
		if err := contextCauseError(ctx, "build session host"); err != nil {
			s.mu.Unlock()
			return s.abortHostBuild(build, host, s.normalizeBuildStop(err))
		}
		s.host = host
		if s.build == build {
			s.build = nil
		}
		build.host = host
		build.err = nil
		s.mu.Unlock()
		close(build.done)
		return host, nil
	}
}

// abortHostBuild retires a host that must not be published and only then
// signals build completion, so close waits for both the builder and the
// partial host.
func (s *acpSession) abortHostBuild(build *sessionHostBuild, host SessionHost, cause error) (SessionHost, error) {
	cause = s.normalizeBuildStop(cause)
	if host != nil {
		cause = s.retireUnpublishedHost(host, cause)
	}
	s.failHostBuild(build, cause)
	return nil, cause
}

func (s *acpSession) failedHostBuild(build *sessionHostBuild, err error) error {
	s.failHostBuild(build, err)
	return err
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
	build.host = nil
	build.err = err
	s.mu.Unlock()
	close(build.done)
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

func (s *acpSession) sessionSpec(trust config.ProjectTrust, events output.EventSink) SessionSpec {
	return SessionSpec{
		ProjectRoot:     s.cwd,
		ExtraRoots:      slices.Clone(s.extraRoots),
		MCPServers:      cloneMCPServers(s.mcpServers),
		ConfigTrust:     trust,
		Events:          events,
		ThreadID:        s.id,
		ResumeSessionID: s.resumeSessionID(),
	}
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
