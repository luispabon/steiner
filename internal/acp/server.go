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
	Factory          SessionFactory
	Store            *session.Store
	LoadConfig       func(root string, trust config.ProjectTrust) (config.Config, error)
	Version          string
	Logger           *slog.Logger
	TrustProcessWide bool
}

// Server serves ACP requests over client connections.
type Server struct {
	opts   ServerOptions
	logger *slog.Logger
	// onConnection is a package-test seam that observes the per-Serve state
	// before protocol I/O starts. Production code leaves it nil.
	onConnection func(*connection)
}

// NewServer creates a Server from opts. A nil Logger discards diagnostics.
func NewServer(opts ServerOptions) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	return &Server{opts: opts, logger: opts.Logger}
}

// Serve runs one ACP connection over in and out until ctx is canceled or the
// peer closes the connection. A peer EOF returns nil; cancellation returns the
// context cause after the connection shuts down.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	logger := s.log()
	hostCtx, cancelHost := context.WithCancelCause(context.WithoutCancel(ctx))
	conn := &connection{server: s, hostCtx: hostCtx}
	if s.onConnection != nil {
		s.onConnection(conn)
	}
	peer, err := newAgentConnection(conn, in, out, logger, conn.attachClient)
	if err != nil {
		cancelHost(context.Canceled)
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
	conn.closeAll(ctx)
	cancelHost(context.Canceled)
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

var _ sdk.Agent = (*connection)(nil)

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
		AuthMethods: []sdk.AuthMethod{},
	}, nil
}

// Prompt is implemented by a later step; before initialize it must reject
// the request.
func (c *connection) Prompt(context.Context, sdk.PromptRequest) (sdk.PromptResponse, error) {
	if err := c.initializeRequired(); err != nil {
		return sdk.PromptResponse{}, err
	}
	return sdk.PromptResponse{}, sdk.NewMethodNotFound(sdk.AgentMethodSessionPrompt)
}

func (c *connection) Cancel(_ context.Context, params sdk.CancelNotification) error {
	if sess, ok := c.registry.lookup(string(params.SessionId)); ok {
		sess.cancelBootstrapTrust()
	}
	return nil
}
