package interactive

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/output"
)

// PhaseDriverHost is what a phase needs from its runtime to host a
// ConversationDriver.
type PhaseDriverHost struct {
	Run           agent.DriverRunFunc
	SetRunFailure func(func(error))
	RunFailure    func() error
	RunTotals     func() (int, agent.StopReason)
	Background    agent.BackgroundAgents
	// SetSink installs the driver as the sink of background completions.
	SetSink func(agent.CompletionSink)
	// Shutdown cancels every background sub-agent and waits for them.
	Shutdown            func(ctx context.Context, cause delegation.CancelCause)
	Events              output.EventSink
	MaxTokensPerEpisode int
	// Steers is the queue the driver reads user steers from; nil when headless.
	Steers *agent.SteerQueue
	// SnapshotOutputs reads the delegation scope's recorded sub-agent outputs
	// for the driver to persist. It must only snapshot the supervisor: the
	// driver calls it under its output mutex, so it must not take the
	// interactive session lock or reenter the driver.
	SnapshotOutputs func() (agent.SubAgentOutputLedger, bool)
	// Images is the phase runtime's image store. Queued and submitted steer
	// images are imported into it, because their markers name the launching
	// session's store instead.
	Images interface {
		Import(data []byte, mediaType string, width, height int) (agent.ImageRef, error)
		Remove(id string)
	}
	// Canceller cancels sub-agents on the user's behalf.
	Canceller interface {
		CancelAgent(agentID string, discard bool) error
		CancelAll() error
	}
}

// phaseCanceller cancels a phase's sub-agents.
type phaseCanceller interface {
	CancelAgent(agentID string, discard bool) error
	CancelAll() error
}

// phaseControl is the user's handle on a running phase: its driver takes
// prompts, steers and stop-turn, its supervisor takes sub-agent cancellation.
// It is registered as a pointer so control routing compares identities instead
// of values: the value holds sinks whose dynamic types need not be comparable.
type phaseControl struct {
	driver    *agent.ConversationDriver
	canceller phaseCanceller
	images    phaseImageStore
	events    output.EventSink
	gate      *phaseControlGate
}

// phaseControlGate admits submits until the phase starts tearing down, so a
// late submit cannot import images into a store that is about to be cleaned
// up. A nil gate admits every submit.
type phaseControlGate struct {
	mu     sync.Mutex
	closed bool
}

// phaseSteerClosedWarning is emitted when a submit arrives after the phase has
// finished, instead of dropping the input silently.
const phaseSteerClosedWarning = "oneshot steer was not delivered: the phase had already finished"

// enter runs fn under the gate unless the phase has closed. It reports whether
// fn ran.
func (g *phaseControlGate) enter(fn func()) bool {
	if g == nil {
		fn()
		return true
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed {
		return false
	}
	fn()
	return true
}

func (g *phaseControlGate) close() {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.closed = true
	g.mu.Unlock()
}

// Submit implements oneshot.PhaseControl. It carries no submission ID.
func (c *phaseControl) Submit(text string, images []agent.ImageBlock) {
	c.SubmitPhase(PhaseSubmission{Text: text, Images: images})
}

// SubmitPhase passes the prompting host's submission ID through image import to
// the driver, so the phase acknowledges the submission it consumed.
func (c *phaseControl) SubmitPhase(sub PhaseSubmission) bool {
	var failure string
	accepted := false
	run := c.gate.enter(func() {
		steer, err := importPhaseSteer(agent.SteerMessage{Text: sub.Text, Images: sub.Images, ID: sub.SubmissionID}, c.images)
		if err != nil {
			failure = phaseSteerImageFailure(err)
			return
		}
		accepted = c.driver.Submit(steer.Text, steer.Images, agent.SubmitMeta{SubmissionID: steer.ID})
		if !accepted {
			for _, image := range steer.Images {
				c.images.Remove(image.ID)
			}
		}
	})
	// Warnings are emitted after enter returns so a sink that calls back into
	// control cannot deadlock on the gate. A failed import delivered nothing,
	// so c.images and the caller's interactive image blocks are unchanged.
	if !run {
		c.warn(phaseSteerClosedWarning)
		return false
	}
	if failure != "" {
		c.warn(failure)
		return false
	}
	return accepted
}

// warn emits a steer delivery warning to the launching session. An unclassified
// kind keeps the notice visible: the TUI hides run-kind warnings after a stop
// error, which is exactly when a late steer fails.
func (c *phaseControl) warn(message string) {
	if c.events == nil {
		return
	}
	c.events.Emit(output.NewConversationWarningEvent("", message))
}

func (c *phaseControl) NotifySteer() { c.driver.NotifySteer() }

func (c *phaseControl) StopTurn() { c.driver.StopTurn() }

func (c *phaseControl) CancelAgent(agentID string, discard bool) error {
	if c.canceller == nil {
		return errors.New("no active delegate cancellation available")
	}
	return c.canceller.CancelAgent(agentID, discard)
}

func (c *phaseControl) CancelAll() error {
	if c.canceller == nil {
		return errors.New("no active delegate cancellation available")
	}
	return c.canceller.CancelAll()
}

// RunPhaseOnDriver runs one phase on a ConversationDriver and returns once the
// conversation is quiescent: idle with no sub-agent pending. Every failure
// path shuts the sub-agents down before the driver settles their results, and
// the driver is always closed, saving a final snapshot, before this returns.
func RunPhaseOnDriver(ctx context.Context, in oneshot.PhaseRunInput, host PhaseDriverHost) (oneshot.RunResult, error) {
	history, prompt, ok := splitPhasePrompt(in.Conversation)
	if !ok {
		return oneshot.RunResult{}, errors.New("run phase: conversation must end with a user message")
	}

	hostCtx, failHost := context.WithCancelCause(ctx)
	defer failHost(nil)
	host.SetRunFailure(failHost)

	gate := &phaseControlGate{}
	driver := agent.NewConversationDriver(agent.DriverOptions{
		Run:                     host.Run,
		Background:              host.Background,
		Steers:                  host.Steers,
		ProcessSteers:           phaseSteerImporter(host.Images),
		Save:                    in.Session.Save,
		SnapshotSubAgentOutputs: host.SnapshotOutputs,
		Events:                  phaseDriverEvents(host.Events, in.RegisterControl != nil),
		MaxTokensPerEpisode:     host.MaxTokensPerEpisode,
	}, history, agent.ConversationLineage{})
	if host.SetSink != nil {
		host.SetSink(driver)
	}
	// The loop outlives phase cancellation so the shutdown below can still hand
	// it the children's cancelled results; Close is what stops it.
	driver.Start(context.WithoutCancel(ctx))
	if in.RegisterControl != nil {
		// The release runs when this function returns, after Close, so control stays with
		// this phase until its driver has settled.
		release := in.RegisterControl(&phaseControl{driver: driver, canceller: host.Canceller, images: host.Images, events: host.Events, gate: gate})
		defer release()
	}
	driver.Submit(prompt.Content, prompt.Images, agent.SubmitMeta{})

	waitErr := driver.WaitQuiescent(hostCtx)
	runErr := host.RunFailure()
	var failure error
	switch {
	case errors.Is(waitErr, agent.ErrEpisodeBudgetExhausted):
		failure = fmt.Errorf("run phase: %w", waitErr)
	case runErr != nil:
		failure = runErr
	case ctx.Err() != nil:
		failure = ctx.Err()
	case waitErr != nil:
		failure = waitErr
	}

	gate.close()
	settleCtx := context.WithoutCancel(ctx)
	if failure != nil {
		host.Shutdown(settleCtx, delegation.CancelCauseSystem)
	}
	driver.Close(settleCtx)
	// Close settles the driver, so the carried request is final here. A failed
	// phase returns it too, as RunResult documents.
	lastMainRequest := driver.LastMainRequest()
	if failure != nil {
		return oneshot.RunResult{LastMainRequest: lastMainRequest}, failure
	}

	snap := driver.Snapshot()
	tokens, stop := host.RunTotals()
	return oneshot.RunResult{
		Conversation:    snap.Conversation,
		Reply:           lastAssistantReply(snap.Conversation),
		Lineage:         snap.Lineage,
		TokenCount:      tokens,
		StopReason:      stop,
		LastMainRequest: lastMainRequest,
	}, nil
}

// lastAssistantReply returns the trimmed content of the last assistant message.
func lastAssistantReply(messages []agent.Message) string {
	if msg, ok := agent.LastAssistantMessage(messages); ok {
		return strings.TrimSpace(msg.Content)
	}
	return ""
}

// splitPhasePrompt separates the trailing user message, which the driver
// submits, from the history before it.
func splitPhasePrompt(conversation []agent.Message) ([]agent.Message, agent.Message, bool) {
	if len(conversation) == 0 || conversation[len(conversation)-1].Role != agent.MessageRoleUser {
		return nil, agent.Message{}, false
	}
	last := len(conversation) - 1
	return conversation[:last], conversation[last], true
}

// phaseDriverEvents forwards driver events to the launching session when the
// phase has interactive control. Headless phases keep conversation state private
// so it cannot overwrite an unrelated session's state.
func phaseDriverEvents(sink output.EventSink, interactive bool) output.EventSink {
	if sink == nil {
		return nil
	}
	return output.SinkFunc(func(event output.Event) {
		if event.Type == output.EventTypeConversationState && !interactive {
			return
		}
		sink.Emit(event)
	})
}
