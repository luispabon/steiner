package acp

import (
	"context"
	"errors"
	"fmt"

	sdk "github.com/caelis-labs/acp-go-sdk"
)

var (
	_ sdk.AgentSessionConfig = (*connection)(nil)
	_ sdk.AgentSessionMode   = (*connection)(nil)
)

// SetSessionConfigOption applies one select option value before or after the
// session host exists, emits config_option_update (and current_mode_update
// when the mode changed), and returns the full refreshed option list.
func (c *connection) SetSessionConfigOption(ctx context.Context, params sdk.SetSessionConfigOptionRequest) (sdk.SetSessionConfigOptionResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.SetSessionConfigOptionResponse{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		sessionID sdk.SessionId
		configID  sdk.SessionConfigId
		value     sdk.SessionConfigValueId
	)
	switch {
	case params.ValueId != nil:
		sessionID = params.ValueId.SessionId
		configID = params.ValueId.ConfigId
		value = params.ValueId.Value
	case params.Boolean != nil:
		return sdk.SetSessionConfigOptionResponse{}, invalidParamsError(fmt.Errorf("config option %q: boolean values are not offered: %w", params.Boolean.ConfigId, errInvalidConfigOption).Error())
	default:
		return sdk.SetSessionConfigOptionResponse{}, invalidParamsError("configId and value are required")
	}
	id := string(sessionID)
	if id == "" {
		return sdk.SetSessionConfigOptionResponse{}, invalidParamsError("sessionId is required")
	}
	sess, ok := c.registry.lookup(id)
	if !ok {
		return sdk.SetSessionConfigOptionResponse{}, c.unknownSessionError(id)
	}
	options, err := c.applySessionConfigOption(ctx, sess, configID, value)
	if err != nil {
		return sdk.SetSessionConfigOptionResponse{}, err
	}
	return sdk.SetSessionConfigOptionResponse{ConfigOptions: options}, nil
}

// SetSessionMode applies the legacy session mode selector through the same
// config option store and update stream as session/set_config_option.
func (c *connection) SetSessionMode(ctx context.Context, params sdk.SetSessionModeRequest) (sdk.SetSessionModeResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.SetSessionModeResponse{}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	id := string(params.SessionId)
	if id == "" {
		return sdk.SetSessionModeResponse{}, invalidParamsError("sessionId is required")
	}
	sess, ok := c.registry.lookup(id)
	if !ok {
		return sdk.SetSessionModeResponse{}, c.unknownSessionError(id)
	}
	if _, err := c.applySessionConfigOption(ctx, sess, configOptionMode, sdk.SessionConfigValueId(params.ModeId)); err != nil {
		return sdk.SetSessionModeResponse{}, err
	}
	return sdk.SetSessionModeResponse{}, nil
}

func (c *connection) applySessionConfigOption(ctx context.Context, sess *acpSession, id sdk.SessionConfigId, value sdk.SessionConfigValueId) ([]sdk.SessionConfigOption, error) {
	options, err := sess.setConfigOption(ctx, id, value, func(updates []sdk.SessionUpdate) error {
		return c.sendConfigUpdates(ctx, sess, updates)
	})
	if err == nil {
		return options, nil
	}
	if errors.Is(err, errInvalidConfigOption) {
		return nil, invalidParamsError(err.Error())
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, dependencyError(err.Error())
}

// sendConfigUpdates emits protocol-owned config and mode updates. After the
// prompt protocol exists they go through the ordered sink; before that they are
// sent directly after the request response when possible.
func (c *connection) sendConfigUpdates(ctx context.Context, sess *acpSession, updates []sdk.SessionUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	if proto := sess.protocolSnapshot(); proto != nil && proto.sink != nil {
		proto.enqueueUpdates(updates)
		return nil
	}
	send := func(sendCtx context.Context) error {
		client := c.client
		if client == nil {
			return nil
		}
		for _, update := range updates {
			if err := client.SessionUpdate(sendCtx, sdk.SessionNotification{
				SessionId: sdk.SessionId(sess.id),
				Update:    update,
			}); err != nil {
				if sendCtx.Err() != nil {
					return sendCtx.Err()
				}
				return dependencyError(fmt.Sprintf("send session update: %v", err))
			}
		}
		return nil
	}
	if err := sdk.AfterResponse(ctx, send); err == nil {
		return nil
	}
	return send(ctx)
}

// loadSessionSkills discovers the published skills for a new descriptor. A
// discovery failure is logged and yields built-in commands only.
func (c *connection) loadSessionSkills(ctx context.Context, sess *acpSession) []SkillInfo {
	if c.server == nil || c.server.opts.LoadSkills == nil {
		return nil
	}
	skills, err := c.server.opts.LoadSkills(ctx, sess.cwd, sess.preConfig)
	if err != nil {
		c.server.log().Warn("acp skill discovery failed", "session_id", sess.id, "error", err)
		return nil
	}
	return skills
}

// sendAvailableCommands publishes the session's available commands after the
// session/new response is written.
func (c *connection) sendAvailableCommands(ctx context.Context, sessionID string, commands []sdk.AvailableCommand) error {
	client := c.client
	if client == nil {
		return errClientUnavailable
	}
	if commands == nil {
		commands = []sdk.AvailableCommand{}
	}
	return client.SessionUpdate(ctx, sdk.SessionNotification{
		SessionId: sdk.SessionId(sessionID),
		Update: sdk.SessionUpdate{AvailableCommandsUpdate: &sdk.SessionAvailableCommandsUpdate{
			SessionUpdate:     "available_commands_update",
			AvailableCommands: commands,
		}},
	})
}
