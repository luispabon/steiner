package acp

import (
	"context"
	"errors"
	"fmt"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
)

// Prompt runs one session/prompt request through the session's ownership
// controller, lazily building the session host when needed. A prompt whose
// first text block invokes a published command runs that command instead:
// control commands reply and end the turn without taking ownership, while
// owned commands (skills and /compact) share the normal ownership wait path.
func (c *connection) Prompt(ctx context.Context, params sdk.PromptRequest) (sdk.PromptResponse, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := c.initializeRequired(); err != nil {
		return sdk.PromptResponse{}, err
	}
	id := string(params.SessionId)
	if id == "" {
		return sdk.PromptResponse{}, invalidParamsError("sessionId is required")
	}
	sess, ok := c.registry.lookup(id)
	if !ok {
		if proto, isChild := c.registry.childOwner(id); isChild {
			return sdk.PromptResponse{}, proto.delegations.childPromptError(id)
		}
		return sdk.PromptResponse{}, sessionNotFoundError(id)
	}

	proto, entry, controlResp, err := c.admitPrompt(ctx, sess, params)
	if err != nil {
		return sdk.PromptResponse{}, err
	}
	if controlResp != nil {
		return *controlResp, nil
	}
	defer entry.cancel()

	host, ensureErr := sess.ensureHost(entry.ctx, c.hostCtx, c.server.opts, c.client, proto.sink)
	if ensureErr != nil {
		return resolvePromptBootstrapFailure(ctx, proto, entry, ensureErr)
	}
	// ensureHost can return an already published host without running
	// publishHostBuild. Publishing and activating here is idempotent, so every
	// successful prompt flow still activates before waiting for settlement.
	proto.publishHost(host)

	res := awaitPromptSettlement(ctx, proto, entry)
	return finishPromptResponse(ctx, proto, res)
}

// resolvePromptBootstrapFailure resolves a prompt whose host bootstrap failed.
// A result the controller already published takes precedence over the bootstrap
// error. dropEntry then releases the entry with different outcomes: a queued
// entry is resolved cancelled, and an owner runs cancelOwnerLocked, which
// resolves the entry when it was never submitted or withdraw returned true,
// hands an acknowledged owner to trySettleLocked, and leaves an owner whose
// withdrawal failed unresolved. dropEntry itself does nothing when the
// controller is closing, the entry already resolved, or the owner is already
// marked cancelled. Only a cancellation bootstrap error polls for a synthesized
// cancelled result, because the SDK can cancel the request context before its
// Cancel handler reaches the controller; a denied or failed bootstrap returns
// ensureErr unchanged.
func resolvePromptBootstrapFailure(ctx context.Context, proto *sessionProtocol, entry *ownershipEntry, ensureErr error) (sdk.PromptResponse, error) {
	res, resolved := pollEntryResult(entry)
	proto.own.dropEntry(entry)
	if resolved {
		return finishPromptResponse(ctx, proto, res)
	}
	if errors.Is(ensureErr, context.Canceled) || errors.Is(ensureErr, context.DeadlineExceeded) {
		// The SDK cancels the prompt request context for session/cancel before
		// its Cancel handler reaches the controller. The queued entry is
		// resolved cancelled; return that outcome instead of a cancellation
		// RPC error.
		if res, ok := pollEntryResult(entry); ok {
			return finishPromptResponse(ctx, proto, res)
		}
	}
	return sdk.PromptResponse{}, ensureErr
}

// awaitPromptSettlement waits for the entry result, dropping the entry when
// the request context ends first. dropEntry does not always resolve the entry:
// the owner cancel path can return before finishEntryLocked when withdraw
// returns false or settlement is held, and an owner already marked cancelled is
// left untouched. The trailing receive therefore waits for controller
// settlement, which can last until session close resolves the entry.
func awaitPromptSettlement(ctx context.Context, proto *sessionProtocol, entry *ownershipEntry) promptResult {
	var res promptResult
	select {
	case res = <-entry.done:
	case <-ctx.Done():
		proto.own.dropEntry(entry)
		res = <-entry.done
	}
	return res
}

// admitPrompt routes a prompt either through a published slash command or the
// normal converted-content admission path. Control commands return their
// response immediately; owned commands and normal prompts return an entry.
func (c *connection) admitPrompt(ctx context.Context, sess *acpSession, params sdk.PromptRequest) (*sessionProtocol, *ownershipEntry, *sdk.PromptResponse, error) {
	if cmd, isCommand := sess.parseCommand(params.Prompt); isCommand {
		var images []agent.ImageBlock
		if !isBuiltinCommand(cmd.Name) {
			var err error
			cmd.Args, images, err = convertSkillCommandContent(cmd.Args, params.Prompt[1:])
			if err != nil {
				return nil, nil, nil, invalidParamsError(err.Error())
			}
		}
		proto, err := sess.ensurePromptProtocol(c)
		if err != nil {
			return nil, nil, nil, dependencyError(err.Error())
		}
		if isControlCommand(cmd.Name) {
			// Control commands bypass admit, so check the failed-close record
			// here too.
			if err := proto.own.closeFailure(); err != nil {
				return nil, nil, nil, sessionCloseFailedError(err)
			}
			resp := runProtocolControlCommand(ctx, sess, proto, cmd)
			return proto, nil, &resp, nil
		}
		submit := ownedCommandSubmitter(sess, proto, cmd, images)
		if commandCompletionGated(cmd) {
			return proto, proto.own.admitCompletion(ctx, submit), nil, nil
		}
		return proto, proto.own.admit(ctx, submit, nil), nil, nil
	}
	text, images, err := convertPromptContent(params.Prompt)
	if err != nil {
		return nil, nil, nil, invalidParamsError(err.Error())
	}
	proto, err := sess.ensurePromptProtocol(c)
	if err != nil {
		return nil, nil, nil, dependencyError(err.Error())
	}
	entry := proto.own.admit(ctx,
		func(submissionID string) error { return proto.submitPrompt(text, images, submissionID) },
		func(submissionID string) error { return proto.steerPrompt(text, images, submissionID) },
	)
	return proto, entry, nil, nil
}

func convertSkillCommandContent(args string, trailing []sdk.ContentBlock) (string, []agent.ImageBlock, error) {
	text, images, err := convertPromptContentAt(trailing, 1)
	if err != nil {
		return "", nil, err
	}
	if text != "" {
		if args != "" {
			args += "\n\n"
		}
		args += text
	}
	return args, images, nil
}

// ownedCommandSubmitter builds the lazy submit callback for an owned command.
// The host action surface is resolved when the callback runs, so a command
// admitted before the first host build still reaches the published session.
func ownedCommandSubmitter(sess *acpSession, proto *sessionProtocol, cmd parsedCommand, images []agent.ImageBlock) func(submissionID string) error {
	return func(submissionID string) error {
		actions := commandActionsForHost(sess.sessionHost(), sess.publishedSkillNames())
		if actions == nil {
			return errSessionRuntimeUnavailable
		}
		submit, ok := ownedCommandSubmissionWithCompletion(proto.ctx, actions, cmd, proto.own.complete, images)
		if !ok || submit == nil {
			return fmt.Errorf("command /%s is unavailable: %w", cmd.Name, errSessionRuntimeUnavailable)
		}
		if err := submit(submissionID); err != nil {
			return err
		}
		if !commandCompletionGated(cmd) {
			proto.refreshConfigOptions()
		}
		return nil
	}
}

// runProtocolControlCommand executes a control command without ownership,
// sends its one-line reply through the ordered sink, and flushes it before the
// end_turn response. /model and /profile changes refresh config options.
func runProtocolControlCommand(ctx context.Context, sess *acpSession, proto *sessionProtocol, cmd parsedCommand) sdk.PromptResponse {
	actions := commandActionsForHost(sess.sessionHost(), sess.publishedSkillNames())
	replier := protocolCommandReplier{proto: proto}
	cmdErr := replyControlCommand(ctx, actions, replier, cmd)
	if cmdErr != nil {
		proto.logger.Debug("acp control command failed", "session_id", proto.sessionID, "command", cmd.Name, "error", cmdErr)
	}
	if cmdErr == nil && (cmd.Name == commandModel || cmd.Name == commandProfile) {
		proto.refreshConfigOptions()
	}
	if err := proto.sink.flush(ctx); err != nil && ctx.Err() == nil {
		proto.logger.Debug("acp control command update flush failed", "session_id", proto.sessionID, "error", err)
	}
	return sdk.PromptResponse{StopReason: sdk.StopReasonEndTurn}
}

// Cancel applies session/cancel as the ownership controller cutoff. Entry
// contexts carry the trust cancellation for the first-prompt bootstrap, so no
// blanket bootstrap trust cancel can hit a prompt admitted after the cutoff.
// A child session id cancels only its delegate. Unknown sessions are harmless.
func (c *connection) Cancel(ctx context.Context, params sdk.CancelNotification) error {
	sess, ok := c.registry.lookup(string(params.SessionId))
	if !ok {
		c.cancelChildSession(ctx, string(params.SessionId))
		return nil
	}
	proto := sess.protocolSnapshot()
	if proto == nil {
		return nil
	}
	proto.own.cancel()
	return nil
}

// cancelChildSession dispatches session/cancel for a child session as a delegate
// cancel of its agent. Dispatch errors are logged because cancel has no reply.
func (c *connection) cancelChildSession(ctx context.Context, id string) {
	proto, ok := c.registry.childOwner(id)
	if !ok {
		return
	}
	cancel, ok := proto.delegations.cancelChild(id)
	if !ok {
		return
	}
	if err := proto.handleAction(ctx, cancel); err != nil {
		proto.logger.Debug("acp child session cancel failed", "session_id", proto.sessionID, "error", err)
	}
}

func pollEntryResult(entry *ownershipEntry) (promptResult, bool) {
	select {
	case res := <-entry.done:
		return res, true
	default:
		return promptResult{}, false
	}
}

func finishPromptResponse(ctx context.Context, proto *sessionProtocol, res promptResult) (sdk.PromptResponse, error) {
	if res.err != nil {
		return sdk.PromptResponse{}, res.err
	}
	if proto != nil && proto.sink != nil {
		// The settled outcome is authoritative. Flush only to keep queued
		// updates ahead of the response; a cancelled request or a closing sink
		// must not convert a resolved outcome into an error.
		if err := proto.sink.flush(ctx); err != nil && ctx.Err() == nil {
			proto.logger.Debug("acp prompt update flush failed", "session_id", proto.sessionID, "error", err)
		}
	}
	return sdk.PromptResponse{StopReason: promptStopReason(res.outcome)}, nil
}

func promptStopReason(outcome promptOutcome) sdk.StopReason {
	if reason, ok := promptOutcomeStopReasons[outcome]; ok {
		return reason
	}
	return sdk.StopReasonEndTurn
}
