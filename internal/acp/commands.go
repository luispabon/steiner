package acp

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/interactive"
)

const (
	commandCompact         = "compact"
	commandStop            = "stop"
	commandCancelSubagents = "cancel-subagents"
	commandProfile         = "profile"
	commandModel           = "model"

	skillArgumentHint   = "arguments"
	profileArgumentHint = "profile name"
	modelArgumentHint   = "model name"
)

var (
	errNotControlCommand   = errors.New("acp: not a control command")
	errUnexpectedArguments = errors.New("takes no arguments")
)

// builtinCommand is one published built-in slash command. control commands
// run immediately without owning a submission; compact owns one.
type builtinCommand struct {
	name        string
	description string
	hint        string
	control     bool
}

// builtinCommands is the published built-in command list, in publish order.
var builtinCommands = []builtinCommand{
	{name: commandCompact, description: "Compact the conversation context"},
	{name: commandStop, description: "Stop the active run", control: true},
	{name: commandCancelSubagents, description: "Cancel all active sub-agents", control: true},
	{name: commandProfile, description: "Switch the active profile", hint: profileArgumentHint, control: true},
	{name: commandModel, description: "Switch the active model", hint: modelArgumentHint, control: true},
}

// SkillInfo is the published metadata of one enabled skill.
type SkillInfo struct {
	Name        string
	Description string
}

// publishedCommands returns the session's available command list: enabled
// skills sorted by name, each with the "arguments" input hint, followed by the
// built-in commands. A skill whose name collides with a built-in is skipped
// because built-in commands keep precedence.
func publishedCommands(skills []SkillInfo) []sdk.AvailableCommand {
	sorted := append([]SkillInfo(nil), skills...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	commands := make([]sdk.AvailableCommand, 0, len(sorted)+len(builtinCommands))
	seen := make(map[string]struct{}, len(sorted)+len(builtinCommands))
	for _, skill := range sorted {
		name := strings.TrimSpace(skill.Name)
		if name == "" || isBuiltinCommand(name) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		commands = append(commands, sdk.AvailableCommand{
			Name:        name,
			Description: skill.Description,
			Input:       commandInput(skillArgumentHint),
		})
	}
	for _, builtin := range builtinCommands {
		commands = append(commands, sdk.AvailableCommand{
			Name:        builtin.name,
			Description: builtin.description,
			Input:       commandInput(builtin.hint),
		})
	}
	return commands
}

func commandInput(hint string) *sdk.AvailableCommandInput {
	if hint == "" {
		return nil
	}
	return &sdk.AvailableCommandInput{Unstructured: &sdk.UnstructuredCommandInput{Hint: hint}}
}

func isBuiltinCommand(name string) bool {
	for _, builtin := range builtinCommands {
		if builtin.name == name {
			return true
		}
	}
	return false
}

func isControlCommand(name string) bool {
	for _, builtin := range builtinCommands {
		if builtin.name == name {
			return builtin.control
		}
	}
	return false
}

// commandSet is the lookup set of published command names.
type commandSet map[string]struct{}

// newCommandSet builds the lookup set of published command names.
func newCommandSet(commands []sdk.AvailableCommand) commandSet {
	set := make(commandSet, len(commands))
	for _, command := range commands {
		if name := strings.TrimSpace(command.Name); name != "" {
			set[name] = struct{}{}
		}
	}
	return set
}

// parsedCommand is one recognised slash command: its published name and the
// trimmed argument text that followed it.
type parsedCommand struct {
	Name string
	Args string
}

func (c parsedCommand) text() string {
	if c.Args == "" {
		return "/" + c.Name
	}
	return "/" + c.Name + " " + c.Args
}

// parsePromptCommand recognises a prompt whose first content block is text
// starting with a published `/name`. Leading whitespace before the slash is
// ignored and the rest of the block after the name is the trimmed argument.
// A non-text first block or an unknown name is not a command.
func parsePromptCommand(blocks []sdk.ContentBlock, published commandSet) (parsedCommand, bool) {
	if len(blocks) == 0 || blocks[0].Text == nil {
		return parsedCommand{}, false
	}
	text := strings.TrimSpace(blocks[0].Text.Text)
	if text == "" || text[0] != '/' {
		return parsedCommand{}, false
	}
	name, args := splitCommandText(text[1:])
	if name == "" {
		return parsedCommand{}, false
	}
	if _, ok := published[name]; !ok {
		return parsedCommand{}, false
	}
	return parsedCommand{Name: name, Args: args}, true
}

func splitCommandText(rest string) (name, args string) {
	idx := strings.IndexFunc(rest, unicode.IsSpace)
	if idx < 0 {
		return rest, ""
	}
	return rest[:idx], strings.TrimSpace(rest[idx:])
}

// commandActions is the narrow interactive surface slash commands drive.
// Skills returns the currently enabled skill names in canonical order.
type commandActions interface {
	Handle(context.Context, interactive.Action) error
	InvokeSkill(context.Context, interactive.SkillInvocation) error
	Skills() []string
}

// interactiveActions adapts the concrete interactive session to command and prompt consumers.
type interactiveActions struct {
	session *interactive.Session
}

func (a interactiveActions) Handle(ctx context.Context, action interactive.Action) error {
	if a.session == nil {
		return errSessionRuntimeUnavailable
	}
	return a.session.Handle(ctx, action)
}

func (a interactiveActions) InvokeSkill(ctx context.Context, in interactive.SkillInvocation) error {
	if a.session == nil {
		return errSessionRuntimeUnavailable
	}
	return a.session.InvokeSkill(ctx, in)
}

func (a interactiveActions) Skills() []string {
	if a.session == nil {
		return nil
	}
	return a.session.Skills()
}

func (a interactiveActions) Steer(ctx context.Context, in interactive.SteerInput) error {
	if a.session == nil {
		return errSessionRuntimeUnavailable
	}
	return a.session.Steer(ctx, in)
}

func (a interactiveActions) WithdrawSubmission(id string) bool {
	return a.session != nil && a.session.WithdrawSubmission(id)
}

func (a interactiveActions) HandoffSession() handoffSession {
	if a.session == nil {
		return nil
	}
	return a.session
}

var _ commandActions = interactiveActions{}
var _ sessionActions = interactiveActions{}

// interactiveActionsFromHost adapts the live session published by host,
// returning a zero value when host or its session is absent.
func interactiveActionsFromHost(host SessionHost) interactiveActions {
	if host == nil {
		return interactiveActions{}
	}
	return interactiveActions{session: host.Session()}
}

// commandActionsFromHost adapts the live session published by host.
func commandActionsFromHost(host SessionHost) commandActions {
	actions := interactiveActionsFromHost(host)
	if actions.session == nil {
		return nil
	}
	return actions
}

// commandActionsForHost adapts the live session published by host. A non-nil
// skills list replaces the session's enabled-skill query, so commands can parse
// every skill published in available_commands_update rather than only the
// skills enabled in the session's prompt context.
func commandActionsForHost(host SessionHost, skills []string) commandActions {
	base := commandActionsFromHost(host)
	if base == nil || skills == nil {
		return base
	}
	return publishedCommandActions{commandActions: base, skills: skills}
}

// publishedCommandActions overrides the skill name set used by command
// parsing while delegating every action to the live session.
type publishedCommandActions struct {
	commandActions
	skills []string
}

func (a publishedCommandActions) Skills() []string { return a.skills }

var _ commandActions = publishedCommandActions{}

// commandReplier sends one agent message chunk for a command reply.
type commandReplier interface {
	Reply(ctx context.Context, text string)
}

// protocolCommandReplier sends command replies through the session protocol's
// ordered update sink.
type protocolCommandReplier struct {
	proto *sessionProtocol
}

func (r protocolCommandReplier) Reply(ctx context.Context, text string) {
	if r.proto == nil {
		return
	}
	r.proto.notifyAgentMessage(ctx, text)
}

// runControlCommand executes one control command on actions and returns the
// one-line reply for the client. A missing or unexpected argument, or an action
// error, returns the matching one-line error as both the reply and the error;
// the caller still sends the reply and ends the turn.
func runControlCommand(ctx context.Context, actions commandActions, cmd parsedCommand) (string, error) {
	if !isControlCommand(cmd.Name) {
		return "", fmt.Errorf("command /%s: %w", cmd.Name, errNotControlCommand)
	}
	if actions == nil {
		err := fmt.Errorf("/%s failed: %w", cmd.Name, errSessionRuntimeUnavailable)
		return singleLine(err.Error()), err
	}
	var (
		action interactive.Action
		arg    string
	)
	switch cmd.Name {
	case commandStop:
		if err := rejectArguments(cmd); err != nil {
			return err.Error(), err
		}
		action = interactive.InterruptActiveRun{}
	case commandCancelSubagents:
		if err := rejectArguments(cmd); err != nil {
			return err.Error(), err
		}
		action = interactive.CancelAllDelegates{}
	case commandProfile:
		name := strings.TrimSpace(cmd.Args)
		if name == "" {
			err := fmt.Errorf("/%s requires a %s", cmd.Name, profileArgumentHint)
			return err.Error(), err
		}
		arg = name
		action = interactive.SwitchProfile{Name: name}
	case commandModel:
		name := strings.TrimSpace(cmd.Args)
		if name == "" {
			err := fmt.Errorf("/%s requires a %s", cmd.Name, modelArgumentHint)
			return err.Error(), err
		}
		arg = name
		action = interactive.SwitchModel{Name: name}
	}
	if err := actions.Handle(ctx, action); err != nil {
		wrapped := fmt.Errorf("/%s failed: %w", cmd.Name, err)
		return singleLine(wrapped.Error()), wrapped
	}
	return singleLine(controlCommandReply(cmd.Name, arg)), nil
}

func rejectArguments(cmd parsedCommand) error {
	if strings.TrimSpace(cmd.Args) != "" {
		return fmt.Errorf("/%s %w", cmd.Name, errUnexpectedArguments)
	}
	return nil
}

func controlCommandReply(name, arg string) string {
	switch name {
	case commandStop:
		return "Stopped the active run."
	case commandCancelSubagents:
		return "Cancelled all active sub-agents."
	case commandProfile:
		return fmt.Sprintf("Switched profile to %s.", arg)
	case commandModel:
		return fmt.Sprintf("Switched model to %s.", arg)
	default:
		return ""
	}
}

// replyControlCommand runs one control command and sends its one-line reply
// through replier. The validation or action error is returned for caller
// logging; the reply was still sent and the caller ends the turn.
func replyControlCommand(ctx context.Context, actions commandActions, replier commandReplier, cmd parsedCommand) error {
	reply, err := runControlCommand(ctx, actions, cmd)
	if reply != "" && replier != nil {
		replier.Reply(ctx, reply)
	}
	return err
}

// singleLine collapses whitespace so every command reply and error stays on
// one line.
func singleLine(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// ownedCommandSubmissionWithCompletion builds the submit callback for an owned
// command. ok reports whether cmd is owned: compact or a currently enabled
// skill. Control commands and unknown names return ok=false. The callback
// matches promptOwnership.admit's submit parameter exactly:
// func(submissionID string) error.
//
// compact submits interactive.TriggerManualCompaction with the command
// arguments as optional steering text and ignores the submission id. A skill
// re-parses with interactive.ParseSkillInvocation against the enabled skills
// and submits interactive.SkillInvocation carrying the controller's submission
// id; a queued-with-warnings result counts as accepted because the prompt was
// submitted. onComplete is a completion callback for manual compaction, which
// emits no correlated acknowledgement event: it receives the controller's
// submission id once the queued compaction finishes, and it is ignored for
// skills, whose prompt is acknowledged by user_input.
func ownedCommandSubmissionWithCompletion(ctx context.Context, actions commandActions, cmd parsedCommand, onComplete func(submissionID string), images []agent.ImageBlock) (func(submissionID string) error, bool) {
	if actions == nil {
		return nil, false
	}
	if cmd.Name == commandCompact {
		steering := strings.TrimSpace(cmd.Args)
		return func(submissionID string) error {
			action := interactive.TriggerManualCompaction{Steering: steering}
			if onComplete != nil {
				action.Done = func() { onComplete(submissionID) }
			}
			return actions.Handle(ctx, action)
		}, true
	}
	if isBuiltinCommand(cmd.Name) {
		return nil, false
	}
	name, args, ok := interactive.ParseSkillInvocation(cmd.text(), actions.Skills())
	if !ok {
		return nil, false
	}
	return func(submissionID string) error {
		err := actions.InvokeSkill(ctx, interactive.SkillInvocation{
			Name:         name,
			Args:         args,
			Images:       images,
			SubmissionID: submissionID,
		})
		var queued *interactive.SkillInvocationQueuedError
		if errors.As(err, &queued) {
			return nil
		}
		return err
	}, true
}

// commandCompletionGated reports whether cmd is acknowledged by an action
// completion callback rather than a correlated user_input event.
func commandCompletionGated(cmd parsedCommand) bool {
	return cmd.Name == commandCompact
}
