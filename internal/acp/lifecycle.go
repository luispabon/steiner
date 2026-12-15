package acp

import (
	"context"
	"errors"
	"fmt"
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
	// sessionNotFoundCode is the ACP Resource not found error code.
	sessionNotFoundCode = -32002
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
		Code:    sessionNotFoundCode,
		Message: "Resource not found",
		Data:    map[string]any{"sessionId": id},
	}
}

func sessionConflictError(id, reason string) *sdk.RequestError {
	return sdk.NewInvalidRequest(map[string]any{"error": reason, "sessionId": id})
}

func closeFailureError(err error) *sdk.RequestError {
	return dependencyError(fmt.Sprintf("close session: %v", err))
}

// NewSession creates a lazy validated descriptor and publishes it on this
// connection without building a session host.
func (c *connection) NewSession(_ context.Context, params sdk.NewSessionRequest) (sdk.NewSessionResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.NewSessionResponse{}, err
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
		err = c.registry.insert(sess)
		if err == nil {
			return sdk.NewSessionResponse{SessionId: sdk.SessionId(id)}, nil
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
		return sdk.CloseSessionResponse{}, sessionNotFoundError(id)
	}
	host, build, call, leader := sess.beginClose()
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
	if build != nil {
		build.cancel(errSessionClosing)
		<-build.done
	}
	closeCtx, cancel := sessionCleanupContext(ctx)
	defer cancel()
	var closeErr error
	if host != nil {
		closeErr = host.Close(closeCtx)
	}
	if closeErr != nil {
		sess.finishClose(call, closeErr)
		return sdk.CloseSessionResponse{}, closeFailureError(closeErr)
	}
	c.registry.detach(id, sess)
	sess.finishClose(call, nil)
	return sdk.CloseSessionResponse{}, nil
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
// descriptor when no host exists, then emits session_info_update. No registry
// or descriptor lock is held across the session call or the client call.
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
		return sdk.SetSessionTitleResponse{}, sessionNotFoundError(id)
	}
	host, hasHost := sess.setTitleBeforeHost(title)
	if hasHost {
		live := host.Session()
		if live == nil {
			return sdk.SetSessionTitleResponse{}, dependencyError("session runtime is unavailable")
		}
		if err := live.Handle(ctx, interactive.RenameSession{Title: title}); err != nil {
			if ctx.Err() != nil {
				return sdk.SetSessionTitleResponse{}, ctx.Err()
			}
			return sdk.SetSessionTitleResponse{}, dependencyError(fmt.Sprintf("rename session: %v", err))
		}
		sess.setTitle(title)
	}
	update := &sdk.SessionSessionInfoUpdate{SessionUpdate: "session_info_update"}
	update.SetTitle(title)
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

// closeAll drains the connection registry and closes every built host with a
// detached bounded cleanup context. It runs after SDK request processing ends.
func (c *connection) closeAll(ctx context.Context) {
	sessions := c.registry.drain()
	if len(sessions) == 0 {
		return
	}
	cleanupCtx, cancel := sessionCleanupContext(ctx)
	defer cancel()
	for _, sess := range sessions {
		host, build, call, leader := sess.beginClose()
		if !leader {
			select {
			case <-call.done:
			case <-cleanupCtx.Done():
			}
			continue
		}
		if build != nil {
			build.cancel(errSessionClosing)
			<-build.done
		}
		var err error
		if host != nil {
			err = host.Close(cleanupCtx)
		}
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
	if parent == nil {
		parent = context.Background()
	}
	return context.WithTimeout(context.WithoutCancel(parent), sessionCloseTimeout)
}
