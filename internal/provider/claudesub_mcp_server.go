package provider

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// claudeSubMCPServerName is the MCP server name the claude CLI sees. The CLI
	// prefixes tool names with "mcp__<server>__", so this fixes the prefix below.
	claudeSubMCPServerName = "steiner"
	// claudeSubToolPrefix is the prefix the claude CLI adds to every tool name
	// published by a server named claudeSubMCPServerName.
	claudeSubToolPrefix = "mcp__" + claudeSubMCPServerName + "__"
	// claudeSubToolNameMax is the MCP tool-name length limit including the prefix.
	claudeSubToolNameMax = 64
	// claudeSubHeartbeat is the default progress-notification interval while a
	// tool call waits for steiner to produce the result.
	claudeSubHeartbeat = 20 * time.Second
	// claudeSubShutdownGrace bounds HTTP-server shutdown before lingering
	// connections (such as a client's standalone SSE stream) are force-closed.
	claudeSubShutdownGrace = 2 * time.Second
	// claudeSubRetiredMax bounds how many completed call ids the host remembers
	// to answer a repeat tools/call immediately. The oldest id is forgotten first.
	claudeSubRetiredMax = 1024
	// claudeSubReplayMax bounds how many claimed results stay replayable for a
	// repeat tools/call. Older claimed ids keep only their completed marker.
	claudeSubReplayMax = 16
)

// claudeSubToolName returns the name the claude CLI publishes for a steiner tool.
// Names that fit the 64-character limit with the mcp__steiner__ prefix are kept
// verbatim; longer names are deterministically shortened with a sha256 suffix.
func claudeSubToolName(name string) string {
	if len(claudeSubToolPrefix)+len(name) <= claudeSubToolNameMax {
		return name
	}
	keep := claudeSubToolNameMax - len(claudeSubToolPrefix) - len("_") - 8
	sum := sha256.Sum256([]byte(name))
	return name[:keep] + "_" + hex.EncodeToString(sum[:4])
}

// claudeSubToolResult is a tool result steiner stores for the claude CLI.
type claudeSubToolResult struct {
	Text    string
	Images  []ImageBlock
	IsError bool
}

// claudeSubCall is the per-tool-use state the host allocates for one tool_use
// id. Ownership lives on this value rather than in maps keyed by the raw id, so
// resolve can only target the exact call it was handed: a cancelled or reused id
// can never be delivered a stale result, and the host never has to remember
// unbounded terminal ids. A call leaves the live set once its handler consumes
// the result or it is cancelled, so the set stays bounded by in-flight calls.
type claudeSubCall struct {
	id         string
	gen        uint64               // owner generation; advances on every attach
	waiter     chan struct{}        // non-nil while a tools/call handler blocks
	result     *claudeSubToolResult // set once by resolve, taken by the handler
	owner      bool                 // a tools/call handler currently owns the call
	opened     bool                 // a tools/call handler attached (the CLI called it)
	done       bool                 // terminal: consumed, cancelled, or host closed
	registered bool                 // beginCall announced the id (the model issued a tool_use)
}

// claudeSubCallState is the outcome of a tools/call trying to own a call.
type claudeSubCallState int

const (
	// claudeSubCallAcquired means the handler now owns the call.
	claudeSubCallAcquired claudeSubCallState = iota
	// claudeSubCallReplay means the id already completed with a kept result.
	claudeSubCallReplay
	// claudeSubCallRetired means the id already completed and is not reopened.
	claudeSubCallRetired
	// claudeSubCallClosed means the host is shutting down.
	claudeSubCallClosed
)

// claudeSubMCPHost is one per-session in-process MCP server. It publishes
// steiner's tool specs over loopback streamable HTTP and answers tools/call from
// results steiner stores with resolve, holding calls open with progress
// heartbeats until the result arrives (D6, D18).
type claudeSubMCPHost struct {
	srv     *mcp.Server
	httpSrv *http.Server
	ln      net.Listener

	url   string
	token string

	// heartbeat is the progress-notification interval; tests shorten it.
	heartbeat time.Duration
	// shutdownGrace bounds HTTP-server shutdown before force-closing; tests
	// shorten it.
	shutdownGrace time.Duration

	mu sync.Mutex
	// calls holds only live calls keyed by tool-use id; tests observe it to
	// follow registration and retirement.
	calls   map[string]*claudeSubCall
	names   map[string]string // published CLI name (prefix stripped) -> steiner tool name
	toolKey string            // fingerprint of the currently published specs
	closed  bool
	closeCh chan struct{}

	// recovered counts supersede and replay events since takeRecovered.
	recovered int
	// onRecovered reports the id of a call whose result a superseded or
	// replayed tools/call handed the CLI, so the delivery audit can drop a
	// lost entry that retry made stale. It runs outside h.mu.
	onRecovered func(id string)

	// retired remembers ids whose calls completed, oldest first in retiredOrder,
	// so a repeat tools/call is answered at once. Bounded by claudeSubRetiredMax.
	retired      map[string]claudeSubRetired
	retiredOrder []string
	// replayOrder holds claimed ids whose stored results are still replayable,
	// oldest first and bounded by claudeSubReplayMax.
	replayOrder []string
}

// newClaudeSubMCPHost starts a loopback MCP host with a random bearer token.
// The token is only ever exposed through writeConfig; it never reaches argv,
// logs, or returned errors.
func newClaudeSubMCPHost() (*claudeSubMCPHost, error) {
	tokenBytes := make([]byte, 32)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, fmt.Errorf("generate claude_subscription mcp token: %w", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen claude_subscription mcp host: %w", err)
	}
	h := &claudeSubMCPHost{
		token:         hex.EncodeToString(tokenBytes),
		ln:            ln,
		heartbeat:     claudeSubHeartbeat,
		shutdownGrace: claudeSubShutdownGrace,
		calls:         map[string]*claudeSubCall{},
		names:         map[string]string{},
		retired:       map[string]claudeSubRetired{},
		closeCh:       make(chan struct{}),
	}
	h.srv = mcp.NewServer(&mcp.Implementation{Name: claudeSubMCPServerName, Version: "1"}, nil)
	h.url = "http://" + ln.Addr().String() + "/mcp"
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return h.srv }, &mcp.StreamableHTTPOptions{})
	mux := http.NewServeMux()
	mux.Handle("/mcp", h.authorize(stream))
	h.httpSrv = &http.Server{Handler: mux, ConnState: claudeSubMCPLogConnState}
	go func() {
		// Serve returns ErrServerClosed after Shutdown; the error carries no token.
		_ = h.httpSrv.Serve(ln)
	}()
	return h, nil
}

// authorize rejects any request whose bearer token does not match with a
// constant-time comparison.
func (h *claudeSubMCPHost) authorize(next http.Handler) http.Handler {
	want := []byte("Bearer " + h.token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := []byte(r.Header.Get("Authorization"))
		if subtle.ConstantTimeCompare(got, want) != 1 {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// setTools republishes the server's tools when the spec set changes. The claude
// CLI always applies the mcp__steiner__ prefix itself, so long names are
// shortened here and recorded for the reverse mapping. Every tool is built and
// checked before the live set changes, so an invalid schema returns an error and
// leaves the previously published tools in place.
func (h *claudeSubMCPHost) setTools(specs []ToolSpec) error {
	key, err := claudeSubToolsKey(specs)
	if err != nil {
		return fmt.Errorf("fingerprint claude_subscription tools: %w", err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if key == h.toolKey {
		return nil
	}
	tools := make([]*mcp.Tool, 0, len(specs))
	names := make(map[string]string, len(specs))
	for _, spec := range specs {
		tool, err := claudeSubPublishedTool(spec)
		if err != nil {
			return fmt.Errorf("publish claude_subscription tool %q: %w", spec.Function.Name, err)
		}
		tools = append(tools, tool)
		names[tool.Name] = spec.Function.Name
	}
	old := make([]string, 0, len(h.names))
	for name := range h.names {
		old = append(old, name)
	}
	h.srv.RemoveTools(old...)
	h.names = names
	for _, tool := range tools {
		h.srv.AddTool(tool, h.callTool)
	}
	h.toolKey = key
	return nil
}

// claudeSubPublishedTool builds the MCP tool for spec with its own copy of the
// input schema. The go-sdk rejects a bad schema by panicking inside AddTool, so
// the tool is first added to a scratch server and that panic becomes an error.
func claudeSubPublishedTool(spec ToolSpec) (tool *mcp.Tool, err error) {
	schema, err := claudeSubToolSchema(spec.Function.Parameters)
	if err != nil {
		return nil, err
	}
	// IdempotentHint is truthful: tools/call never executes the tool, it only
	// waits for the result of a tool_use steiner already ran from the stream.
	tool = &mcp.Tool{
		Name:        claudeSubToolName(spec.Function.Name),
		Description: spec.Function.Description,
		InputSchema: schema,
		Meta:        mcp.Meta{"anthropic/alwaysLoad": true},
		Annotations: &mcp.ToolAnnotations{IdempotentHint: true},
	}
	defer func() {
		if r := recover(); r != nil {
			tool, err = nil, fmt.Errorf("go-sdk rejected input schema: %v", r)
		}
	}()
	mcp.NewServer(&mcp.Implementation{Name: claudeSubMCPServerName, Version: "1"}, nil).AddTool(tool, nil)
	return tool, nil
}

// claudeSubToolSchema returns a copy of a tool's input schema. A missing type
// becomes "object"; any other type is an error, since the go-sdk requires an
// object schema. The copy keeps the registry's map from being modified.
func claudeSubToolSchema(params map[string]any) (map[string]any, error) {
	if params == nil {
		return map[string]any{"type": "object"}, nil
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal input schema: %w", err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, fmt.Errorf("copy input schema: %w", err)
	}
	typ, ok := schema["type"]
	if !ok {
		schema["type"] = "object"
		return schema, nil
	}
	if typ != "object" {
		return nil, fmt.Errorf("input schema type must be \"object\", got %v", typ)
	}
	return schema, nil
}

// steinerToolName maps a CLI-published tool name back to the steiner tool name.
func (h *claudeSubMCPHost) steinerToolName(cliName string) string {
	stripped := strings.TrimPrefix(cliName, claudeSubToolPrefix)
	h.mu.Lock()
	defer h.mu.Unlock()
	if name, ok := h.names[stripped]; ok {
		return name
	}
	return stripped
}

// callTool answers one tools/call. The claude CLI tags each call with the
// tool_use id in _meta["claudecode/toolUseId"]; the result may have been stored
// before this handler ran or may arrive later via resolve (D18). While waiting
// it emits progress heartbeats so the CLI keeps the SSE response open.
func (h *claudeSubMCPHost) callTool(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	id, _ := req.Params.Meta["claudecode/toolUseId"].(string)
	sessionID := ""
	if req.Session != nil {
		sessionID = req.Session.ID()
	}
	claudeSubMCPLogCallArrived(id, req.Params.Name, sessionID)
	branch := "result"
	defer func() { claudeSubMCPLogCallExited(id, branch) }()
	if id == "" {
		branch = "missing-id"
		return claudeSubMCPTextResult("missing tool use id", true), nil
	}

	opened := h.openCall(id)
	deliver := func(r claudeSubToolResult) *mcp.CallToolResult {
		if opened.recoveredKind != "" {
			// The retry got its result to the CLI after all, so a lost audit
			// entry for this id is stale.
			h.noteRecoveredDelivery(id)
		}
		return claudeSubMCPResult(r)
	}
	switch opened.state {
	case claudeSubCallClosed:
		branch = "closed"
		return claudeSubMCPCancelledResult(), nil
	case claudeSubCallReplay:
		// A repeat of a claimed id gets its kept result back at once.
		branch = "replay"
		return deliver(*opened.replay), nil
	case claudeSubCallRetired:
		// The id completed without a kept result. A repeat (CLI retry) is
		// answered now rather than held open for a result that will never be
		// resolved.
		branch = "retired"
		return claudeSubMCPTextResult("tool call already completed", true), nil
	}
	call, waiter, gen := opened.call, opened.waiter, opened.gen
	if waiter == nil {
		// resolve ran before this tools/call; hand the stored result back.
		if r, ok := h.claimResult(call, gen); ok {
			return deliver(r), nil
		}
		branch = h.callMissBranch(call, gen)
		return claudeSubMCPCancelledResult(), nil
	}

	timer := time.NewTimer(h.heartbeat)
	defer timer.Stop()
	elapsed := time.Duration(0)
	for {
		select {
		case <-waiter:
			// A superseded handler wakes stale and returns cancelled without
			// touching the call now owned by the newer request.
			if r, ok := h.claimResult(call, gen); ok {
				return deliver(r), nil
			}
			branch = h.callMissBranch(call, gen)
			return claudeSubMCPCancelledResult(), nil
		case <-ctx.Done():
			branch = "ctx-done"
			h.cancelCall(call, gen)
			return claudeSubMCPCancelledResult(), nil
		case <-h.closeCh:
			branch = "closed"
			h.cancelCall(call, gen)
			return claudeSubMCPCancelledResult(), nil
		case <-timer.C:
			elapsed += h.heartbeat
			if token := req.Params.GetProgressToken(); token != nil {
				params := &mcp.ProgressNotificationParams{
					ProgressToken: token,
					Progress:      elapsed.Seconds(),
					Message:       "steiner is running the tool",
				}
				// Best effort: a failed heartbeat must not end the tool call.
				_ = req.Session.NotifyProgress(ctx, params)
			}
			timer.Reset(h.heartbeat)
		}
	}
}

// callMissBranch names why a handler that woke or arrived pre-resolved got no
// result: a stale generation was superseded by a newer request, anything else
// means the call was cancelled or retired before a result reached it.
func (h *claudeSubMCPHost) callMissBranch(call *claudeSubCall, gen uint64) string {
	h.mu.Lock()
	current := call != nil && call.gen == gen
	h.mu.Unlock()
	if !current {
		return "stale-gen"
	}
	return "cancelled-waiter"
}

// Close shuts the HTTP server down and releases every blocked call.
func (h *claudeSubMCPHost) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	h.clearStoredResultsLocked()
	h.mu.Unlock()
	h.cancelAll()
	close(h.closeCh)
	ctx, cancel := context.WithTimeout(context.Background(), h.shutdownGrace)
	defer cancel()
	err := h.httpSrv.Shutdown(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		// A client can hold a standalone SSE stream open, keeping Shutdown
		// waiting; force any remaining connections closed.
		return h.httpSrv.Close()
	}
	return err
}
