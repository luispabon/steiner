package acp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/session"
)

var _ sdk.AgentLoader = (*connection)(nil)

// LoadSession resolves the requested thread for the request cwd, replays its
// latest underlying stored record, and publishes a lazy descriptor under that
// thread ID. The load reserves the ID while it resolves and replays so a
// concurrent load fails and no prompt can attach to an unpublished session;
// replay updates are sent during the load call before the response, and
// available_commands_update follows the response. The host is still built at the
// first prompt, resuming the resolved record so the conversation continues.
func (c *connection) LoadSession(ctx context.Context, params sdk.LoadSessionRequest) (sdk.LoadSessionResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.LoadSessionResponse{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if c.server.opts.Store == nil {
		return sdk.LoadSessionResponse{}, dependencyError("session store is not configured")
	}
	id := string(params.SessionId)
	if strings.TrimSpace(id) == "" {
		return sdk.LoadSessionResponse{}, invalidParamsError("sessionId is required")
	}
	cwd, err := canonicalSessionCwd(params.Cwd)
	if err != nil {
		return sdk.LoadSessionResponse{}, invalidParamsError(err.Error())
	}
	if err := c.registry.reserveLoad(id); err != nil {
		return sdk.LoadSessionResponse{}, loadReserveError(id, err)
	}
	published := false
	defer func() {
		if !published {
			c.registry.releaseLoad(id)
		}
	}()
	record, rpcErr := c.loadStoredSession(id, cwd)
	if rpcErr != nil {
		return sdk.LoadSessionResponse{}, rpcErr
	}
	sess, err := newSessionDescriptor(c.server.opts, id, params.Cwd, params.AdditionalDirectories, params.McpServers)
	if err != nil {
		return sdk.LoadSessionResponse{}, loadDescriptorError(err)
	}
	if err := requireAuth(sess.preConfig); err != nil {
		return sdk.LoadSessionResponse{}, err
	}
	sess.setResumeSessionID(record.ID)
	sess.suppressHostReplay = true
	seedLoadedConfigOptions(sess, record)
	sess.setPublishedSkills(c.loadSessionSkills(ctx, sess))
	if err := c.replayLoadedSession(ctx, sess.id, record); err != nil {
		if ctx.Err() != nil {
			return sdk.LoadSessionResponse{}, ctx.Err()
		}
		return sdk.LoadSessionResponse{}, dependencyError(fmt.Sprintf("replay session: %v", err))
	}
	if err := c.registry.publishLoaded(sess); err != nil {
		return sdk.LoadSessionResponse{}, loadSessionInsertError(id, err)
	}
	published = true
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
	return sdk.LoadSessionResponse{
		Modes:         sessionModesState(mode),
		ConfigOptions: options,
	}, nil
}

// loadStoredSession resolves the request thread and cwd to its newest stored
// record and loads it from disk.
func (c *connection) loadStoredSession(id, cwd string) (session.Session, *sdk.RequestError) {
	// Child sessions are never stored, so refuse them before the store lookup.
	if _, isChild := c.registry.childOwner(id); isChild {
		return session.Session{}, c.unknownSessionError(id)
	}
	entry, ok, err := resolveLoadSession(c.server.opts.Store, id, cwd)
	if err != nil {
		return session.Session{}, dependencyError(fmt.Sprintf("load session: %v", err))
	}
	if !ok {
		return session.Session{}, sessionNotFoundError(id)
	}
	record, err := c.server.opts.Store.Load(entry.ID)
	if err != nil {
		return session.Session{}, dependencyError(fmt.Sprintf("load session: %v", err))
	}
	return record, nil
}

// resolveLoadSession returns the newest stored record in the requested thread
// for cwd. The client-supplied ID is both the ACP session ID and the thread ID;
// a legacy record without a ThreadID is its own thread. After a workflow
// handoff the thread has several underlying records, so the newest UpdatedAt
// wins.
func resolveLoadSession(store *session.Store, id, cwd string) (session.IndexEntry, bool, error) {
	entries, err := store.List()
	if err != nil {
		return session.IndexEntry{}, false, fmt.Errorf("list sessions: %w", err)
	}
	var (
		best  session.IndexEntry
		found bool
	)
	for _, entry := range entries {
		if entry.ProjectRoot != cwd {
			continue
		}
		threadID := entry.ThreadID
		if threadID == "" {
			threadID = entry.ID
		}
		if threadID != id {
			continue
		}
		if !found || newerSessionEntry(entry, best) {
			best, found = entry, true
		}
	}
	return best, found, nil
}

func loadDescriptorError(err error) *sdk.RequestError {
	if isInvalidSessionInput(err) {
		return invalidParamsError(err.Error())
	}
	return dependencyError(err.Error())
}

func loadReserveError(id string, err error) *sdk.RequestError {
	switch {
	case errors.Is(err, errSessionActive):
		return sessionConflictError(id, "session is active")
	case errors.Is(err, errSessionLoading):
		return sessionConflictError(id, "session is loading")
	case errors.Is(err, errSessionDeleting):
		return sessionConflictError(id, "session delete already in progress")
	default:
		return dependencyError(err.Error())
	}
}

func loadSessionInsertError(id string, err error) *sdk.RequestError {
	switch {
	case errors.Is(err, errSessionExists):
		return sessionConflictError(id, "session is active")
	case errors.Is(err, errSessionDeleting):
		return sessionConflictError(id, "session delete already in progress")
	case errors.Is(err, errSessionLoading):
		return sessionConflictError(id, "session is loading")
	default:
		return dependencyError(err.Error())
	}
}

// replayLoadedSession sends the stored conversation updates for one load call
// through the client connection, honoring the connection capabilities.
func (c *connection) replayLoadedSession(ctx context.Context, sessionID string, record session.Session) error {
	client := c.client
	if client == nil {
		return errClientUnavailable
	}
	caps, _ := c.capabilities()
	return replayUpdates(replayOptions{
		messages:  record.Lineage.FullMessages(),
		ledger:    record.SubAgentLedger,
		outputs:   record.SubAgentOutputs,
		caps:      caps,
		sessionID: sessionID,
		emit: func(target string, update sdk.SessionUpdate) error {
			return client.SessionUpdate(ctx, sdk.SessionNotification{
				SessionId: sdk.SessionId(target),
				Update:    update,
			})
		},
	})
}

// seedLoadedConfigOptions shows the loaded record's persisted mode and model in
// the pre-host response when the pre-host config offers them. Values the host
// changes while resuming reconcile through a later config_option_update.
func seedLoadedConfigOptions(sess *acpSession, record session.Session) {
	values := make(map[sdk.SessionConfigId]sdk.SessionConfigValueId, 2)
	if mode := strings.TrimSpace(record.Mode); mode != "" {
		values[configOptionMode] = sdk.SessionConfigValueId(mode)
	}
	if model := strings.TrimSpace(record.ModelRef); model != "" {
		values[configOptionModel] = sdk.SessionConfigValueId(model)
	}
	if len(values) == 0 {
		return
	}
	coord := sess.configCoordinator()
	coord.mu.Lock()
	defer coord.mu.Unlock()
	coord.store.seedLoaded(values)
}
