package acp

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/session"
)

// wiringSessionStore is a no-op session store: it keeps the session identity
// rotation active during conversation clears without touching disk.
type wiringSessionStore struct{}

func (wiringSessionStore) Save(session.Session) error { return nil }

func (wiringSessionStore) Load(string) (session.Session, error) {
	return session.Session{}, os.ErrNotExist
}

func (wiringSessionStore) List() ([]session.IndexEntry, error) { return nil, nil }

func (wiringSessionStore) ReadHistory(string) (string, error) { return "", os.ErrNotExist }

type wiringLiveOptions struct {
	mode              config.ExecutionMode
	configure         func(*config.Config)
	runner            func(*interactive.Session, context.Context, interactive.RunInput) (interactive.RunResult, error)
	compact           func(context.Context, []agent.Message, agent.ConversationLineage, agent.LastMainRequest, []provider.ToolSpec, string) ([]agent.Message, bool, bool, error)
	skills            []string
	delegateCanceller interactive.DelegateCanceller
	choices           []modelcatalog.ModelChoice
	resolved          map[string]provider.ResolvedModel
}

// wiringLive is one scripted interactive session built behind the ACP factory.
type wiringLive struct {
	live        *interactive.Session
	host        *promptTestHost
	tap         *raceEventTap
	completions chan agent.CompletionSink
}

func newWiringLive(spec SessionSpec, opts wiringLiveOptions) (*wiringLive, error) {
	mode := opts.mode
	if mode == "" {
		mode = config.ExecutionModeBuild
	}
	tap := newRaceEventTap(spec.Events)
	cfg := config.Config{Modes: config.ModesConfig{Default: mode}}
	if opts.configure != nil {
		opts.configure(&cfg)
	}
	capture := &wiringLive{completions: make(chan agent.CompletionSink, 1)}
	live, err := interactive.NewSession(interactive.Dependencies{
		BaseEvents:        tap,
		WorkDir:           spec.ProjectRoot,
		Config:            cfg,
		ThreadID:          spec.ThreadID,
		SessionStore:      wiringSessionStore{},
		SkillNames:        opts.skills,
		DelegateCanceller: opts.delegateCanceller,
		SetCompletionSink: func(sink agent.CompletionSink) {
			select {
			case capture.completions <- sink:
			default:
			}
		},
	})
	if err != nil {
		return nil, err
	}
	runner := opts.runner
	live.SetRunner(&promptTestRunner{
		onRun: func(ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
			if runner != nil {
				return runner(live, ctx, in)
			}
			return promptTestCompleted(in, "done"), nil
		},
		onCompact: opts.compact,
	})
	host := &promptTestHost{session: live, choices: opts.choices, resolved: opts.resolved}
	capture.live, capture.host, capture.tap = live, host, tap
	return capture, nil
}

func wiringFactory(lives chan<- *wiringLive, opts func(SessionSpec) wiringLiveOptions) *bootstrapScriptedFactory {
	return &bootstrapScriptedFactory{build: func(_ context.Context, _ int, spec SessionSpec) (SessionHost, error) {
		live, err := newWiringLive(spec, opts(spec))
		if err != nil {
			return nil, err
		}
		lives <- live
		return live.host, nil
	}}
}

func wiringStartConnection(t *testing.T, factory SessionFactory, client sdk.Client) (*sdk.ClientSideConnection, *connection) {
	t.Helper()
	opts := ServerOptions{Factory: factory, LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil)}
	sdkClient, conn, _, _ := startLifecyclePipe(t, opts, client)
	initializeLifecycleClient(t, sdkClient)
	return sdkClient, conn
}

// wiringRecordingActions wraps the live session actions and records every
// handled action for assertions.
type wiringRecordingActions struct {
	inner sessionActions

	mu      sync.Mutex
	actions []interactive.Action
	changed chan struct{}
}

func (a *wiringRecordingActions) record(action interactive.Action) {
	a.mu.Lock()
	a.actions = append(a.actions, action)
	close(a.changed)
	a.changed = make(chan struct{})
	a.mu.Unlock()
}

func (a *wiringRecordingActions) Handle(ctx context.Context, action interactive.Action) error {
	a.record(action)
	return a.inner.Handle(ctx, action)
}

func (a *wiringRecordingActions) Steer(ctx context.Context, in interactive.SteerInput) error {
	return a.inner.Steer(ctx, in)
}

func (a *wiringRecordingActions) WithdrawSubmission(id string) bool {
	return a.inner.WithdrawSubmission(id)
}

func (a *wiringRecordingActions) HandoffSession() handoffSession {
	return a.inner.HandoffSession()
}

func (a *wiringRecordingActions) snapshot() []interactive.Action {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.actions)
}

func (a *wiringRecordingActions) waitForAction(t *testing.T, what string, pred func(interactive.Action) bool) interactive.Action {
	t.Helper()
	for {
		a.mu.Lock()
		actions := slices.Clone(a.actions)
		changed := a.changed
		a.mu.Unlock()
		for _, action := range actions {
			if pred(action) {
				return action
			}
		}
		select {
		case <-changed:
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for %s action", what)
			return nil
		}
	}
}

// wiringInstallRecorder replaces the live action surface before host
// activation with a recording wrapper around the real interactive session, so
// every protocol action, including the initial prompt submit, is observable.
func wiringInstallRecorder(proto *sessionProtocol, live *interactive.Session) *wiringRecordingActions {
	rec := &wiringRecordingActions{
		inner:   interactiveActions{session: live},
		changed: make(chan struct{}),
	}
	var actions sessionActions = rec
	proto.live.Store(&actions)
	return rec
}

// wiringClient records permission requests and session updates with a
// broadcast signal for deterministic test waits.
type wiringClient struct {
	mu         sync.Mutex
	permission func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)
	requests   []sdk.RequestPermissionRequest
	updates    []sdk.SessionNotification
	changed    chan struct{}
}

func newWiringClient() *wiringClient {
	return &wiringClient{changed: make(chan struct{})}
}

func (c *wiringClient) setPermission(fn func(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)) {
	c.mu.Lock()
	c.permission = fn
	c.mu.Unlock()
}

func (c *wiringClient) broadcastLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *wiringClient) RequestPermission(ctx context.Context, req sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	c.mu.Lock()
	c.requests = append(c.requests, req)
	fn := c.permission
	c.broadcastLocked()
	c.mu.Unlock()
	if fn == nil {
		return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
	}
	return fn(ctx, req)
}

func (c *wiringClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params)
	c.broadcastLocked()
	c.mu.Unlock()
	return nil
}

func (c *wiringClient) waitPermissionRequests(t *testing.T, want int) []sdk.RequestPermissionRequest {
	t.Helper()
	for {
		c.mu.Lock()
		if len(c.requests) >= want {
			out := slices.Clone(c.requests)
			c.mu.Unlock()
			return out
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for %d permission requests", want)
			return nil
		}
	}
}

func (c *wiringClient) waitAgentChunk(t *testing.T, sessionID sdk.SessionId, want string) {
	t.Helper()
	for {
		c.mu.Lock()
		for _, notification := range c.updates {
			if notification.SessionId != sessionID || notification.Update.AgentMessageChunk == nil {
				continue
			}
			if text := notification.Update.AgentMessageChunk.Content.Text; text != nil && text.Text == want {
				c.mu.Unlock()
				return
			}
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-time.After(testTimeout):
			t.Fatalf("timed out waiting for agent chunk %q", want)
			return
		}
	}
}

func (c *wiringClient) agentChunkTexts(sessionID sdk.SessionId) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, notification := range c.updates {
		if notification.SessionId != sessionID || notification.Update.AgentMessageChunk == nil {
			continue
		}
		if text := notification.Update.AgentMessageChunk.Content.Text; text != nil {
			out = append(out, text.Text)
		}
	}
	return out
}
