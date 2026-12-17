package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/session"
)

const (
	// sessionCloseTimeout bounds host teardown for one RPC close and for the
	// detached cleanup pass that runs after the connection ends.
	sessionCloseTimeout = 5 * time.Second
	// resourceNotFoundCode is the ACP Resource not found error code
	// (sdk.ErrorCodeResourceNotFound), shared by unknown sessions and missing
	// editor files.
	resourceNotFoundCode = -32002
	// sessionCreateAttempts bounds session ID collision retries on insert.
	sessionCreateAttempts = 5
)

var (
	_ sdk.AgentSessionLister  = (*connection)(nil)
	_ sdk.AgentSessionCloser  = (*connection)(nil)
	_ sdk.AgentSessionDeleter = (*connection)(nil)
	_ sdk.AgentSessionTitle   = (*connection)(nil)
)

func invalidParamsError(message string) *sdk.RequestError {
	return sdk.NewInvalidParams(map[string]any{"error": message})
}

func dependencyError(message string) *sdk.RequestError {
	return sdk.NewInternalError(map[string]any{"error": message})
}

// sessionNotFoundError reports an unknown session ID with the ID preserved in
// the error data, matching the ACP session not found shape.
func sessionNotFoundError(id string) *sdk.RequestError {
	return &sdk.RequestError{
		Code:    resourceNotFoundCode,
		Message: "Resource not found",
		Data:    map[string]any{"sessionId": id},
	}
}

// unknownSessionError reports a session id the registry does not hold. A child
// session is live but is configured, closed and loaded only through its parent,
// so its id gets -32600 naming the parent instead of -32002.
func (c *connection) unknownSessionError(id string) *sdk.RequestError {
	proto, ok := c.registry.childOwner(id)
	if !ok {
		return sessionNotFoundError(id)
	}
	return sdk.NewInvalidRequest(map[string]any{
		"error":           "session is a child sub-agent session; address its parent session instead",
		"sessionId":       id,
		"parentSessionId": proto.sessionID,
	})
}

func sessionConflictError(id, reason string) *sdk.RequestError {
	return sdk.NewInvalidRequest(map[string]any{"error": reason, "sessionId": id})
}

func closeFailureError(err error) *sdk.RequestError {
	return dependencyError(fmt.Sprintf("close session: %v", err))
}

// sessionCloseFailedError rejects prompts on a session whose last close failed
// and which therefore still needs a successful session/close.
func sessionCloseFailedError(err error) *sdk.RequestError {
	return dependencyError(fmt.Sprintf("session failed to close: %v; close the session again before prompting", err))
}

// NewSession creates a lazy validated descriptor and publishes it on this
// connection without building a session host. The response carries the legacy
// modes state and the pre-host config option list; available_commands_update
// follows immediately after the response is written.
func (c *connection) NewSession(ctx context.Context, params sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.NewSessionResponse{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var lastErr error
	for range sessionCreateAttempts {
		id, err := newSessionID()
		if err != nil {
			return sdk.NewSessionResponse{}, dependencyError(err.Error())
		}
		sess, err := newSessionDescriptor(c.server.opts, id, params.Cwd, params.AdditionalDirectories, params.McpServers)
		if err != nil {
			if isInvalidSessionInput(err) {
				return sdk.NewSessionResponse{}, invalidParamsError(err.Error())
			}
			return sdk.NewSessionResponse{}, dependencyError(err.Error())
		}
		if err := requireAuth(sess.preConfig); err != nil {
			return sdk.NewSessionResponse{}, err
		}
		sess.setPublishedSkills(c.loadSessionSkills(ctx, sess))
		err = c.registry.insert(sess)
		if err == nil {
			options := sess.initialConfigOptions()
			mode, _ := currentModeValue(options)
			commands := sess.availableCommands()
			if err := sdk.AfterResponse(ctx, func(afterCtx context.Context) error {
				return c.sendAvailableCommands(afterCtx, sess.id, commands)
			}); err != nil {
				c.server.log().Debug("acp available commands update registration failed",
					"session_id", sess.id,
					"error", err,
				)
			}
			return sdk.NewSessionResponse{
				SessionId:     sdk.SessionId(id),
				Modes:         sessionModesState(mode),
				ConfigOptions: options,
			}, nil
		}
		// A drained registry rejects late handlers instead of retrying a collision.
		if errors.Is(err, errSessionClosing) {
			return sdk.NewSessionResponse{}, dependencyError(err.Error())
		}
		if !errors.Is(err, errSessionExists) && !errors.Is(err, errSessionDeleting) {
			return sdk.NewSessionResponse{}, dependencyError(err.Error())
		}
		lastErr = err
	}
	return sdk.NewSessionResponse{}, dependencyError(fmt.Sprintf("create session id: %v", lastErr))
}

// ListSessions lists stored sessions filtered by the canonical requested cwd.
// Invalid paths and cursors map to invalid params.
func (c *connection) ListSessions(_ context.Context, params sdk.ListSessionsRequest) (sdk.ListSessionsResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.ListSessionsResponse{}, err
	}
	if c.server.opts.Store == nil {
		return sdk.ListSessionsResponse{}, dependencyError("session store is not configured")
	}
	if params.Cwd == nil {
		return sdk.ListSessionsResponse{}, invalidParamsError("cwd is required")
	}
	cwd, err := canonicalSessionCwd(*params.Cwd)
	if err != nil {
		return sdk.ListSessionsResponse{}, invalidParamsError(err.Error())
	}
	cursor := ""
	if params.Cursor != nil {
		cursor = *params.Cursor
	}
	resp, err := listStoredSessions(c.server.opts.Store, cwd, cursor)
	if err != nil {
		if errors.Is(err, errInvalidCursor) {
			return sdk.ListSessionsResponse{}, invalidParamsError(err.Error())
		}
		return sdk.ListSessionsResponse{}, dependencyError(err.Error())
	}
	return resp, nil
}

// CloseSession closes an active descriptor and its built host, then detaches
// the matching descriptor. A concurrent close waits for the first attempt
// instead of closing the host twice. The descriptor stays reserved in the
// registry until teardown finishes so delete and reload cannot race it.
func (c *connection) CloseSession(ctx context.Context, params sdk.CloseSessionRequest) (sdk.CloseSessionResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.CloseSessionResponse{}, err
	}
	id := string(params.SessionId)
	if id == "" {
		return sdk.CloseSessionResponse{}, invalidParamsError("sessionId is required")
	}
	sess, ok := c.registry.lookup(id)
	if !ok {
		return sdk.CloseSessionResponse{}, c.unknownSessionError(id)
	}
	return c.closeSession(ctx, sess, sessionCloseTimeout)
}

// closeSession performs the leader or follower close for one descriptor. It
// uses timeout for the shared cleanup context that bounds both build retirement
// and host.Close; tests call it with a short timeout without changing the real
// production bound.
func (c *connection) closeSession(ctx context.Context, sess *acpSession, timeout time.Duration) (sdk.CloseSessionResponse, error) {
	host, build, hostCancel, call, leader := sess.beginClose()
	if !leader {
		select {
		case <-call.done:
			if call.err != nil {
				return sdk.CloseSessionResponse{}, closeFailureError(call.err)
			}
			return sdk.CloseSessionResponse{}, nil
		case <-ctx.Done():
			return sdk.CloseSessionResponse{}, ctx.Err()
		}
	}
	cleanupCtx, cancel := sessionCleanupContextWithTimeout(ctx, timeout)
	defer cancel()
	proto := sess.protocolSnapshot()
	opts := sessionTeardownOptions{
		cancelHostOnError: false,
		closeSinkOnError:  false,
		logMessage:        "acp session bootstrap did not finish during close",
	}
	if closeErr := c.teardownSessionHost(cleanupCtx, sess, opts, host, build, hostCancel, proto); closeErr != nil {
		// The descriptor stays registered for a retried close. Record the
		// failure on the already terminal controller so prompts fail until
		// that retry succeeds; hostCancel stays for the retry too.
		if proto != nil {
			proto.own.failClose(closeErr)
		}
		sess.finishClose(call, closeErr)
		return sdk.CloseSessionResponse{}, closeFailureError(closeErr)
	}
	c.registry.detach(sess.id, sess)
	sess.finishClose(call, nil)
	return sdk.CloseSessionResponse{}, nil
}

// sessionTeardownOptions selects how teardownSessionHost handles a host close
// failure and which message it logs when an in-flight build does not retire. A
// retried RPC close keeps the host lifetime for the retry; the shutdown drain
// cancels the lifetime and closes the sink regardless.
type sessionTeardownOptions struct {
	cancelHostOnError bool
	closeSinkOnError  bool
	logMessage        string
}

// teardownSessionHost runs the shared teardown sequence for one descriptor
// leader: close the prompt controller and bridges, retire an in-flight build,
// close the host, cancel the host lifetime, and close the update sink. It
// returns the host close error and leaves finishClose to the caller.
func (c *connection) teardownSessionHost(ctx context.Context, sess *acpSession, opts sessionTeardownOptions, host SessionHost, build *sessionHostBuild, hostCancel context.CancelCauseFunc, proto *sessionProtocol) error {
	if proto != nil {
		proto.own.close()
		proto.closeBridges(ctx)
	}
	if build != nil {
		build.cancel(errSessionClosing)
		select {
		case <-build.done:
		case <-ctx.Done():
			c.server.log().Debug(opts.logMessage, "session_id", sess.id)
		}
	}
	var closeErr error
	if host != nil {
		closeErr = host.Close(ctx)
	}
	if closeErr != nil && !opts.cancelHostOnError {
		return closeErr
	}
	if hostCancel != nil {
		hostCancel(context.Canceled)
	}
	if proto != nil && (closeErr == nil || opts.closeSinkOnError) {
		proto.closeSink(ctx)
	}
	return closeErr
}

// DeleteSession refuses active or closing descriptors atomically against
// insert, then removes the stored thread outside the registry lock. A delete
// reservation keeps the ID unavailable to insert for the duration of the disk
// I/O and is always released.
func (c *connection) DeleteSession(_ context.Context, params sdk.DeleteSessionRequest) (sdk.DeleteSessionResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.DeleteSessionResponse{}, err
	}
	id := string(params.SessionId)
	if id == "" {
		return sdk.DeleteSessionResponse{}, invalidParamsError("sessionId is required")
	}
	if c.server.opts.Store == nil {
		return sdk.DeleteSessionResponse{}, dependencyError("session store is not configured")
	}
	if err := c.registry.reserveDelete(id); err != nil {
		switch {
		case errors.Is(err, errSessionActive):
			return sdk.DeleteSessionResponse{}, sessionConflictError(id, "session is active")
		case errors.Is(err, errSessionDeleting):
			return sdk.DeleteSessionResponse{}, sessionConflictError(id, "session delete already in progress")
		case errors.Is(err, errSessionClosing):
			return sdk.DeleteSessionResponse{}, dependencyError(err.Error())
		default:
			return sdk.DeleteSessionResponse{}, dependencyError(err.Error())
		}
	}
	defer c.registry.releaseDelete(id)

	removed, err := c.server.opts.Store.DeleteThread(id)
	if err != nil {
		return sdk.DeleteSessionResponse{}, dependencyError(fmt.Sprintf("delete session: %v", err))
	}
	if removed == 0 {
		return sdk.DeleteSessionResponse{}, sessionNotFoundError(id)
	}
	return sdk.DeleteSessionResponse{}, nil
}

// SetSessionTitle updates a built session through RenameSession, or updates the
// descriptor when no host exists, then emits session_info_update through the
// ordered sink once the prompt protocol exists, or directly before that. No
// registry or descriptor lock is held across the session call or the client
// call.
func (c *connection) SetSessionTitle(ctx context.Context, params sdk.SetSessionTitleRequest) (sdk.SetSessionTitleResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.SetSessionTitleResponse{}, err
	}
	id := string(params.SessionId)
	if id == "" {
		return sdk.SetSessionTitleResponse{}, invalidParamsError("sessionId is required")
	}
	title := strings.TrimSpace(session.TitleFromPrompt(params.Title))
	if title == "" {
		return sdk.SetSessionTitleResponse{}, invalidParamsError("title is required")
	}
	client := c.client
	if client == nil {
		return sdk.SetSessionTitleResponse{}, dependencyError("acp client connection is unavailable")
	}
	sess, ok := c.registry.lookup(id)
	if !ok {
		return sdk.SetSessionTitleResponse{}, c.unknownSessionError(id)
	}
	if err := c.persistSessionTitle(ctx, sess, title); err != nil {
		return sdk.SetSessionTitleResponse{}, err
	}
	update := &sdk.SessionSessionInfoUpdate{SessionUpdate: "session_info_update"}
	update.SetTitle(title)
	if proto := sess.protocolSnapshot(); proto != nil && proto.sink != nil {
		proto.enqueueUpdates([]sdk.SessionUpdate{{SessionInfoUpdate: update}})
		return sdk.SetSessionTitleResponse{Title: title}, nil
	}
	err := client.SessionUpdate(ctx, sdk.SessionNotification{
		SessionId: sdk.SessionId(id),
		Update:    sdk.SessionUpdate{SessionInfoUpdate: update},
	})
	if err != nil {
		if ctx.Err() != nil {
			return sdk.SetSessionTitleResponse{}, ctx.Err()
		}
		return sdk.SetSessionTitleResponse{}, dependencyError(fmt.Sprintf("send session update: %v", err))
	}
	return sdk.SetSessionTitleResponse{Title: title}, nil
}

func (c *connection) persistSessionTitle(ctx context.Context, sess *acpSession, title string) error {
	sess.titleMu.Lock()
	defer sess.titleMu.Unlock()
	if err := sess.closingErr(); err != nil {
		return dependencyError(err.Error())
	}
	resumeID := sess.resumeSessionID()
	if resumeID != "" && sess.sessionHost() == nil {
		if c.server.opts.Store == nil {
			return dependencyError("session store is not configured")
		}
		if err := c.server.opts.Store.SetTitle(resumeID, title); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return sessionNotFoundError(resumeID)
			}
			return dependencyError(fmt.Sprintf("persist session title: %v", err))
		}
	}
	host, hasHost := sess.setTitleBeforeHost(title)
	if hasHost {
		live := host.Session()
		if live == nil {
			return dependencyError("session runtime is unavailable")
		}
		if err := live.Handle(ctx, interactive.RenameSession{Title: title}); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return dependencyError(fmt.Sprintf("rename session: %v", err))
		}
		sess.setTitle(title)
	}
	return nil
}

// closeAll drains the connection registry and closes every built host with a
// detached bounded cleanup context. It runs after SDK request processing ends.
func (c *connection) closeAll(ctx context.Context) {
	c.closeAllWithTimeout(ctx, sessionCloseTimeout)
}

// closeAllWithTimeout bounds build retirement and host teardown for the whole
// drained registry; tests call it with a short timeout.
func (c *connection) closeAllWithTimeout(ctx context.Context, timeout time.Duration) {
	sessions := c.registry.drain()
	if len(sessions) == 0 {
		return
	}
	cleanupCtx, cancel := sessionCleanupContextWithTimeout(ctx, timeout)
	defer cancel()
	for _, sess := range sessions {
		host, build, hostCancel, call, leader := sess.beginClose()
		if !leader {
			select {
			case <-call.done:
			case <-cleanupCtx.Done():
			}
			continue
		}
		proto := sess.protocolSnapshot()
		opts := sessionTeardownOptions{
			cancelHostOnError: true,
			closeSinkOnError:  true,
			logMessage:        "acp session bootstrap did not finish during shutdown",
		}
		err := c.teardownSessionHost(cleanupCtx, sess, opts, host, build, hostCancel, proto)
		sess.finishClose(call, err)
		if err != nil {
			c.server.log().Debug("acp session close failed during shutdown",
				"session_id", sess.id,
				"error", err,
			)
		}
	}
}

func sessionCleanupContext(parent context.Context) (context.Context, context.CancelFunc) {
	return sessionCleanupContextWithTimeout(parent, sessionCloseTimeout)
}

func sessionCleanupContextWithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(parent), timeout)
}
