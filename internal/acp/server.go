package acp

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/session"
)

// ServerOptions configures an ACP protocol server.
type ServerOptions struct {
	Factory    SessionFactory
	Store      *session.Store
	LoadConfig func(root string, trust config.ProjectTrust) (config.Config, error)
	// LoadSkills discovers the invocable skills for a session root before the
	// host builds. Nil publishes only the built-in commands.
	LoadSkills func(ctx context.Context, root string, cfg config.Config) ([]SkillInfo, error)
	// CodexLogin runs the Codex ChatGPT browser sign-in for the authenticate
	// method. Nil advertises no auth methods.
	CodexLogin       func(ctx context.Context) error
	Version          string
	ConfigPath       string
	Logger           *slog.Logger
	TrustProcessWide bool
}

func (o ServerOptions) inspectOptions(cwd string) config.LoadOptions {
	return config.LoadOptions{WorkingDir: cwd, CLI: config.CLIOverrides{ConfigPath: o.ConfigPath}}
}

// Server serves ACP requests over client connections.
type Server struct {
	opts   ServerOptions
	logger *slog.Logger
	auth   *authenticator
	// onConnection is a package-test seam that observes the per-Serve state
	// before protocol I/O starts. Production code leaves it nil.
	onConnection func(*connection)
}

// NewServer creates a Server from opts. A nil Logger discards diagnostics.
func NewServer(opts ServerOptions) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Server{opts: opts, logger: opts.Logger, auth: newAuthenticator(opts.CodexLogin)}
}

// Serve runs one ACP connection over in and out until ctx is canceled or the
// peer closes the connection. A peer EOF returns nil; cancellation returns the
// context cause after the connection shuts down.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	logger := s.log()
	hostCtx, cancelHost := context.WithCancelCause(context.WithoutCancel(ctx))
	conn := &connection{server: s, hostCtx: hostCtx}
	defer func() {
		conn.closeAll(ctx)
		cancelHost(context.Canceled)
	}()
	if s.onConnection != nil {
		s.onConnection(conn)
	}
	peer, err := newAgentConnection(conn, in, out, logger, conn.attachClient)
	if err != nil {
		return err
	}
	defer func() { _ = peer.Close() }()

	waitDone := make(chan error, 1)
	go func() { waitDone <- peer.Wait(context.Background()) }()

	var serveErr error
	select {
	case <-ctx.Done():
		_ = peer.Close()
		<-waitDone
		serveErr = context.Cause(ctx)
	case err := <-waitDone:
		if err != nil && !errors.Is(err, sdk.ErrPeerClosed) && !errors.Is(err, sdk.ErrConnectionClosed) {
			serveErr = err
		}
	}
	return serveErr
}

func (s *Server) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.New(slog.DiscardHandler)
}

// connection is the per-Serve protocol state. It holds the captured client
// connection so agent-to-client calls outlive individual request contexts, the
// connection-scoped host lifetime that outlives prompt requests until closeAll,
// and the lazy session registry scoped to this connection.
type connection struct {
	server   *Server
	hostCtx  context.Context
	client   clientConn
	caps     atomic.Pointer[clientCapabilities]
	registry sessionRegistry
}

var (
	_ sdk.Agent              = (*connection)(nil)
	_ sdk.AgentAuthenticator = (*connection)(nil)
)

func (c *connection) attachClient(conn clientConn) {
	c.client = conn
}

func (c *connection) capabilities() (clientCapabilities, bool) {
	caps := c.caps.Load()
	if caps == nil {
		return clientCapabilities{}, false
	}
	return *caps, true
}

func (c *connection) initializeRequired() error {
	if _, ok := c.capabilities(); !ok {
		return sdk.NewInvalidRequest(map[string]any{"error": "initialize required"})
	}
	return nil
}

func (c *connection) Initialize(_ context.Context, params sdk.InitializeRequest) (sdk.InitializeResponse, error) {
	caps := clientCapabilitiesFromSDK(params.ClientCapabilities)
	c.caps.Store(&caps)
	c.server.log().Debug("acp client initialized",
		"protocol_version", params.ProtocolVersion,
		"fs_read_text_file", caps.readTextFile,
		"fs_write_text_file", caps.writeTextFile,
		"subagents", caps.subagents,
		"compaction", caps.compaction,
		"notices", caps.notices,
	)
	return sdk.InitializeResponse{
		ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion),
		AgentInfo: &sdk.Implementation{
			Name:    "steiner",
			Title:   sdk.Ptr("Steiner"),
			Version: c.server.opts.Version,
		},
		AgentCapabilities: sdk.AgentCapabilities{
			LoadSession: true,
			PromptCapabilities: sdk.PromptCapabilities{
				Image:           true,
				EmbeddedContext: true,
			},
			McpCapabilities: sdk.McpCapabilities{Http: true},
			SessionCapabilities: sdk.SessionCapabilities{
				AdditionalDirectories: &sdk.SessionAdditionalDirectoriesCapabilities{},
				Close:                 &sdk.SessionCloseCapabilities{},
				Delete:                &sdk.SessionDeleteCapabilities{},
				List:                  &sdk.SessionListCapabilities{},
				Title:                 &sdk.SessionTitleCapabilities{},
			},
		},
		AuthMethods: c.server.auth.authMethods(),
	}, nil
}

// Authenticate runs the named initialize-advertised authentication method.
func (c *connection) Authenticate(ctx context.Context, params sdk.AuthenticateRequest) (sdk.AuthenticateResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.AuthenticateResponse{}, err
	}
	if err := c.server.auth.authenticate(ctx, params.MethodId); err != nil {
		return sdk.AuthenticateResponse{}, err
	}
	return sdk.AuthenticateResponse{}, nil
}
