// Package acp serves the Agent Client Protocol for steiner sessions.
package acp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"

	sdk "github.com/caelis-labs/acp-go-sdk"
)

// clientConn is the agent-to-client call surface the server uses. It is
// implemented by the SDK connection captured once per Serve call, so calls
// made after a request returns still reach the client.
type clientConn interface {
	SessionUpdate(ctx context.Context, params sdk.SessionNotification) error
	RequestPermission(ctx context.Context, params sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error)
	ReadTextFile(ctx context.Context, params sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error)
	WriteTextFile(ctx context.Context, params sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error)
}

var _ clientConn = (*sdk.AgentSideConnection)(nil)

// clientCapabilities records the client capabilities the server honors. The
// server records a snapshot at initialize; nil means initialize has not run.
type clientCapabilities struct {
	readTextFile  bool
	writeTextFile bool
	subagents     bool
	compaction    bool
	notices       bool
}

func clientCapabilitiesFromSDK(caps sdk.ClientCapabilities) clientCapabilities {
	out := clientCapabilities{
		readTextFile:  caps.Fs.ReadTextFile,
		writeTextFile: caps.Fs.WriteTextFile,
		subagents:     caps.Subagents != nil,
	}
	if caps.Session != nil {
		out.compaction = caps.Session.Compaction != nil
		out.notices = caps.Session.Notices != nil
	}
	return out
}

// newAgentConnection builds the SDK connection for one Serve call. The
// connection starts only after bind captures it as the server's client
// connection, so no inbound frame can be dispatched before capture.
func newAgentConnection(agent sdk.Agent, in io.Reader, out io.Writer, logger *slog.Logger, bind func(clientConn)) (*sdk.AgentSideConnection, error) {
	var peer *sdk.AgentSideConnection
	raw, err := sdk.NewUnstartedConnection(func(ctx context.Context, method string, params json.RawMessage) (any, *sdk.RequestError) {
		return peer.Handle(ctx, method, params)
	}, out, in, sdk.ConnectionOptions{Logger: logger})
	if err != nil {
		return nil, fmt.Errorf("create acp connection: %w", err)
	}
	peer = sdk.NewAgentSideConnectionView(raw, agent)
	bind(peer)
	raw.Start()
	return peer, nil
}
