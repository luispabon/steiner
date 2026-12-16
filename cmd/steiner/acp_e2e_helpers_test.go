package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/tool/builtin"
)

const (
	acpE2EProjectCallID   = "call_mutate_1"
	acpE2EOutsideCallID   = "call_mutate_2"
	acpE2EOutsideFileName = "approved.txt"
	acpE2EOutsideFileBody = "approved outside the project\n"
)

// buildACPE2EBinary builds ./cmd/steiner from the module root into the test's
// temp dir.
func buildACPE2EBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "steiner")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	build := acpBuildCommand(ctx, bin)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/steiner: %v\n%s", err, out)
	}
	return bin
}

// acpBuildCommand returns the go build command for the ACP binary. It uses the
// host environment snapshot captured before TestMain isolated the profile, so
// the build reuses the host Go module cache instead of creating a read-only
// tree in the test temp root that cleanup cannot delete.
func acpBuildCommand(ctx context.Context, bin string) *exec.Cmd {
	build := exec.CommandContext(ctx, "go", "build", "-o", bin, "./cmd/steiner")
	build.Dir = filepath.Join("..", "..")
	build.Env = slices.Clone(hostEnv)
	return build
}

// TestACPE2EBuildUsesHostEnv proves the ACP build command gets the host
// environment snapshot rather than the test process's isolated environment.
func TestACPE2EBuildUsesHostEnv(t *testing.T) {
	prev := hostEnv
	t.Cleanup(func() { hostEnv = prev })
	hostEnv = []string{"HOME=/host/home", "GOMODCACHE=/host/modcache"}
	t.Setenv("GOMODCACHE", "/isolated/modcache")

	cmd := acpBuildCommand(t.Context(), "steiner")
	if len(cmd.Env) == 0 {
		t.Fatal("build env is empty; a nil Env inherits the isolated environment")
	}
	if !slices.Equal(cmd.Env, hostEnv) {
		t.Errorf("build env = %q, want %q", cmd.Env, hostEnv)
	}
	if slices.Contains(cmd.Env, "GOMODCACHE=/isolated/modcache") {
		t.Errorf("build env = %q, want no isolated GOMODCACHE", cmd.Env)
	}
}

// acpE2EEnv scrubs the child environment down to the home, XDG and PATH
// variables, so no provider credentials from the host reach it.
func acpE2EEnv(home, cacheHome string) []string {
	return []string{
		"HOME=" + home,
		"USERPROFILE=" + home,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
		"XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"),
		"XDG_CACHE_HOME=" + cacheHome,
		"PATH=" + os.Getenv("PATH"),
	}
}

// acpE2EConfigOptions adds optional config sections for tests beyond the
// default ACP end-to-end flow.
type acpE2EConfigOptions struct {
	subAgents        bool
	retryMaxAttempts int
}

// writeACPE2EConfig points the user config at the scripted provider. The sandbox
// is off: with it on, Linux rewrites every path under the host /tmp (where
// t.TempDir lives) into the sandbox tmp dir, so the mutate write never reaches
// the project. Re-enable once internal/tool rewriteTmpPath stops rewriting
// project-root paths.
func writeACPE2EConfig(t *testing.T, home, baseURL string) {
	t.Helper()
	writeACPE2EConfigWith(t, home, baseURL, acpE2EConfigOptions{})
}

func writeACPE2EConfigWith(t *testing.T, home, baseURL string, opts acpE2EConfigOptions) {
	t.Helper()
	dir := filepath.Join(home, ".config", "steiner")
	mustMkdirAll(t, dir)
	var modelOpts strings.Builder
	if opts.retryMaxAttempts > 0 {
		fmt.Fprintf(&modelOpts, `      retry:
        enabled: true
        max_attempts: %d
        initial_backoff: 1ms
        max_backoff: 1ms
        retry_after_max: 1ms
`, opts.retryMaxAttempts)
	}
	var topOpts strings.Builder
	if opts.subAgents {
		topOpts.WriteString("sub_agent:\n  enabled: true\n")
	}
	writeFile(t, filepath.Join(dir, "config.yaml"), fmt.Sprintf(`providers:
  local:
    type: openai_compat
    base_url: %s/v1
models:
  discovery_enabled: false
  profiles:
    default:
      default_model: test
  definitions:
    test:
      provider: local
      id: test-model
%s      advanced:
        limits:
          max_output_tokens: 256
          context_window: 128000
sandbox:
  enabled: false
%s`, baseURL, modelOpts.String(), topOpts.String()))
}

// newACPE2EProvider starts a strict OpenAI-compatible chat completions stub.
// It scripts the project mutate, outside mutate, and final response in order,
// routing tool results by call ID. Any other request fails the test.
func newACPE2EProvider(t *testing.T, outsideDir string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var req struct {
			Stream   bool            `json:"stream"`
			Messages []acpE2EMessage `json:"messages"`
		}
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var reply acpE2EReply
		hasToolResult := func(id string) bool {
			return slices.ContainsFunc(req.Messages, func(m acpE2EMessage) bool {
				return m.Role == "tool" && m.ToolCallID == id
			})
		}
		switch {
		case hasToolResult(acpE2EProjectCallID) && hasToolResult(acpE2EOutsideCallID):
			reply = acpE2EReply{content: acpE2EFinalText}
		case hasToolResult(acpE2EProjectCallID):
			reply = acpE2EReply{toolName: "mutate", toolID: acpE2EOutsideCallID, path: filepath.Join(outsideDir, acpE2EOutsideFileName), contentBody: acpE2EOutsideFileBody}
		case bytes.Contains(body, []byte(acpE2EPromptMarker)):
			reply = acpE2EReply{content: acpE2ELeadText, toolName: "mutate", toolID: acpE2EProjectCallID, path: acpE2EFileName, contentBody: acpE2EFileBody}
		default:
			t.Errorf("unscripted model request: %s", body)
			http.Error(w, "unscripted model request", http.StatusBadRequest)
			return
		}
		if err := writeACPE2EReply(w, req.Stream, reply); err != nil {
			t.Errorf("write scripted reply: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// acpE2EMessage is the part of a chat message the stub routes on.
type acpE2EMessage struct {
	Role       string `json:"role"`
	ToolCallID string `json:"tool_call_id"`
}

type acpE2EReply struct {
	content     string
	toolName    string
	toolID      string
	arguments   string // raw JSON arguments; mutate input is built when empty
	path        string
	contentBody string
}

// writeACPE2EReply writes one chat completion as SSE when stream is set and as a
// single JSON body otherwise.
func writeACPE2EReply(w http.ResponseWriter, stream bool, reply acpE2EReply) error {
	finish := "stop"
	var toolCalls []map[string]any
	if reply.toolName != "" {
		finish = "tool_calls"
		args := []byte(reply.arguments)
		if len(args) == 0 {
			var err error
			args, err = json.Marshal(builtin.MutateInput{Operations: []builtin.MutateOperation{{
				Type:    "create",
				Path:    reply.path,
				Content: reply.contentBody,
			}}})
			if err != nil {
				return fmt.Errorf("marshal mutate input: %w", err)
			}
		}
		toolCalls = []map[string]any{{
			"index": 0,
			"id":    reply.toolID,
			"type":  "function",
			"function": map[string]any{
				"name":      reply.toolName,
				"arguments": string(args),
			},
		}}
	}
	if !stream {
		message := map[string]any{"role": "assistant", "content": reply.content}
		if toolCalls != nil {
			message["tool_calls"] = toolCalls
		}
		w.Header().Set("Content-Type", "application/json")
		return json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
		})
	}
	w.Header().Set("Content-Type", "text/event-stream")
	if reply.content != "" {
		if err := writeACPE2EEvent(w, map[string]any{"role": "assistant", "content": reply.content}, ""); err != nil {
			return err
		}
	}
	if toolCalls != nil {
		if err := writeACPE2EEvent(w, map[string]any{"tool_calls": toolCalls}, ""); err != nil {
			return err
		}
	}
	if err := writeACPE2EEvent(w, map[string]any{}, finish); err != nil {
		return err
	}
	_, err := io.WriteString(w, "data: [DONE]\n\n")
	return err
}

// writeACPE2EEvent writes one chat completion chunk with the given delta.
func writeACPE2EEvent(w io.Writer, delta map[string]any, finish string) error {
	choice := map[string]any{"index": 0, "delta": delta}
	if finish != "" {
		choice["finish_reason"] = finish
	}
	raw, err := json.Marshal(map[string]any{"choices": []map[string]any{choice}})
	if err != nil {
		return fmt.Errorf("marshal chunk: %w", err)
	}
	_, err = fmt.Fprintf(w, "data: %s\n\n", raw)
	return err
}

// acpE2EFrame is one JSON-RPC 2.0 message in either direction.
type acpE2EFrame struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *acpE2ERPCError `json:"error,omitempty"`
}

type acpE2ERPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// acpE2EPeer is the client side of the child's ACP connection over its stdio
// pipes. It answers agent requests, records session updates, and records every
// stdout line that is not a JSON-RPC 2.0 frame as a problem.
type acpE2EPeer struct {
	stdin   io.Writer
	done    chan struct{} // closed when the stdout reader stops
	changed chan struct{} // signals a new session update

	writeMu sync.Mutex
	nextID  int // only the test goroutine calls call, so it needs no lock

	mu          sync.Mutex
	pending     map[string]chan acpE2EFrame
	updates     []acpE2EUpdate
	errs        []error
	lines       int
	permissions []acpE2EPermission
}

func newACPE2EPeer(stdin io.Writer) *acpE2EPeer {
	return &acpE2EPeer{
		stdin:   stdin,
		done:    make(chan struct{}),
		changed: make(chan struct{}, 1),
		pending: map[string]chan acpE2EFrame{},
	}
}

// readLoop reads stdout until EOF. Each newline-terminated line is one frame.
// A partial final line is a problem.
func (p *acpE2EPeer) readLoop(r io.Reader) {
	defer close(p.done)
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if err == nil {
			p.handleLine(bytes.TrimSuffix(line, []byte("\n")))
			continue
		}
		if len(line) > 0 {
			p.addProblem(fmt.Errorf("stdout ends with a line that has no newline: %q", line))
		}
		if !errors.Is(err, io.EOF) {
			p.addProblem(fmt.Errorf("read stdout: %w", err))
		}
		return
	}
}

func (p *acpE2EPeer) handleLine(line []byte) {
	p.mu.Lock()
	p.lines++
	p.mu.Unlock()
	var f acpE2EFrame
	if err := json.Unmarshal(line, &f); err != nil {
		p.addProblem(fmt.Errorf("stdout line is not JSON: %q: %w", line, err))
		return
	}
	if f.JSONRPC != "2.0" {
		p.addProblem(fmt.Errorf("stdout line has jsonrpc %q, want \"2.0\": %q", f.JSONRPC, line))
		return
	}
	switch {
	case f.Method != "" && f.ID != nil:
		p.handleRequest(f)
	case f.Method != "":
		p.handleNotification(f)
	case f.ID != nil && (f.Result != nil || f.Error != nil):
		p.deliver(f)
	default:
		p.addProblem(fmt.Errorf("stdout line is not a request, notification or response: %q", line))
	}
}

func (p *acpE2EPeer) handleRequest(f acpE2EFrame) {
	if f.Method == "session/request_permission" {
		p.answerPermission(f)
		return
	}
	p.addProblem(fmt.Errorf("unexpected agent request %s", f.Method))
	if err := p.respond(f.ID, nil, &acpE2ERPCError{Code: -32601, Message: "method not found"}); err != nil {
		p.addProblem(err)
	}
}

// answerPermission selects the first allow_once option. An offer without one is
// a problem, and the agent gets an error so it does not wait forever.
func (p *acpE2EPeer) answerPermission(f acpE2EFrame) {
	var req struct {
		SessionID string `json:"sessionId"`
		ToolCall  struct {
			ToolCallID string `json:"toolCallId"`
		} `json:"toolCall"`
		Options []struct {
			OptionID string `json:"optionId"`
			Kind     string `json:"kind"`
		} `json:"options"`
	}
	if err := json.Unmarshal(f.Params, &req); err != nil {
		p.addProblem(fmt.Errorf("decode session/request_permission: %w", err))
	}
	optionID := ""
	for _, opt := range req.Options {
		if opt.Kind == "allow_once" {
			optionID = opt.OptionID
			break
		}
	}
	var err error
	if optionID != "" {
		p.mu.Lock()
		p.permissions = append(p.permissions, acpE2EPermission{SessionID: req.SessionID, ToolCallID: req.ToolCall.ToolCallID, Options: slices.Clone(req.Options), SelectedOptionID: optionID})
		p.mu.Unlock()
		err = p.respond(f.ID, map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": optionID}}, nil)
	} else {
		p.addProblem(errors.New("session/request_permission offered no allow_once option"))
		err = p.respond(f.ID, nil, &acpE2ERPCError{Code: -32602, Message: "no allow_once option"})
	}
	if err != nil {
		p.addProblem(err)
	}
}

// handleNotification records session updates. Other notifications carry nothing
// the test asserts, so they are ignored.
func (p *acpE2EPeer) handleNotification(f acpE2EFrame) {
	if f.Method != "session/update" {
		return
	}
	u, err := parseACPE2EUpdate(f.Params)
	if err != nil {
		p.addProblem(err)
		return
	}
	p.mu.Lock()
	p.updates = append(p.updates, u)
	p.mu.Unlock()
	select {
	case p.changed <- struct{}{}:
	default:
	}
}

func (p *acpE2EPeer) deliver(f acpE2EFrame) {
	key := string(f.ID)
	p.mu.Lock()
	ch, ok := p.pending[key]
	delete(p.pending, key)
	p.mu.Unlock()
	if !ok {
		p.addProblem(fmt.Errorf("response for unknown id %s", key))
		return
	}
	ch <- f
}

// respond answers an agent request with result, or with rpcErr when it is set.
func (p *acpE2EPeer) respond(id json.RawMessage, result any, rpcErr *acpE2ERPCError) error {
	f := acpE2EFrame{JSONRPC: "2.0", ID: id, Error: rpcErr}
	if rpcErr == nil {
		raw, err := json.Marshal(result)
		if err != nil {
			return fmt.Errorf("marshal response: %w", err)
		}
		f.Result = raw
	}
	return p.write(f)
}

func (p *acpE2EPeer) write(f acpE2EFrame) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return fmt.Errorf("marshal frame: %w", err)
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if _, err := p.stdin.Write(append(raw, '\n')); err != nil {
		return fmt.Errorf("write frame: %w", err)
	}
	return nil
}

// call sends a request and waits for its response. It returns early when ctx
// ends or steiner acp closes stdout.
func (p *acpE2EPeer) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	rawParams, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("%s: marshal params: %w", method, err)
	}
	p.nextID++
	id := json.RawMessage(strconv.Itoa(p.nextID))
	ch := make(chan acpE2EFrame, 1)
	p.mu.Lock()
	p.pending[string(id)] = ch
	p.mu.Unlock()
	if err := p.write(acpE2EFrame{JSONRPC: "2.0", ID: id, Method: method, Params: rawParams}); err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	select {
	case f := <-ch:
		if f.Error != nil {
			return nil, fmt.Errorf("%s: %s (code %d)", method, f.Error.Message, f.Error.Code)
		}
		return f.Result, nil
	case <-ctx.Done():
		return nil, fmt.Errorf("%s: %w", method, ctx.Err())
	case <-p.done:
		return nil, fmt.Errorf("%s: steiner acp closed stdout", method)
	}
}

func (p *acpE2EPeer) callInto(ctx context.Context, method string, params, out any) error {
	raw, err := p.call(ctx, method, params)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("%s: decode result: %w", method, err)
	}
	return nil
}

// waitFor reports whether cond holds for the recorded updates before ctx ends.
// It returns once stdout closes, after a final check.
func (p *acpE2EPeer) waitFor(ctx context.Context, cond func([]acpE2EUpdate) bool) bool {
	for {
		if cond(p.snapshot()) {
			return true
		}
		select {
		case <-p.changed:
		case <-p.done:
			return cond(p.snapshot())
		case <-ctx.Done():
			return false
		}
	}
}

func (p *acpE2EPeer) snapshot() []acpE2EUpdate {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.updates)
}

func (p *acpE2EPeer) problems() []error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.errs)
}

func (p *acpE2EPeer) lineCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lines
}

func (p *acpE2EPeer) permissionSnapshot() []acpE2EPermission {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.permissions)
}

type acpE2EPermission struct {
	SessionID  string
	ToolCallID string
	Options    []struct {
		OptionID string `json:"optionId"`
		Kind     string `json:"kind"`
	}
	SelectedOptionID string
}

func (p *acpE2EPeer) addProblem(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.errs = append(p.errs, err)
}

// acpE2EUpdate is the part of a session/update notification the test checks.
type acpE2EUpdate struct {
	Kind            string
	SessionID       string // session/update params sessionId
	UpdateSessionID string // subagent_update child session id
	ToolCallID      string
	Status          string       // tool_call_update status
	Text            string       // agent_message_chunk text
	ToolText        string       // tool_call_update text content
	State           string       // subagent_update state.state
	StopReason      string       // subagent_update state.stopReason
	Diff            *acpE2EBlock // first diff block of a tool_call_update
}

// acpE2EBlock is one content block: text for agent chunks, diff or wrapped
// content for tool updates.
type acpE2EBlock struct {
	Type    string       `json:"type"`
	Text    string       `json:"text"`
	Path    string       `json:"path"`
	NewText string       `json:"newText"`
	Content *acpE2EBlock `json:"content,omitempty"`
}

// acpE2ESessionInfo is one session/list entry.
type acpE2ESessionInfo struct {
	SessionID string `json:"sessionId"`
}

func parseACPE2EUpdate(params json.RawMessage) (acpE2EUpdate, error) {
	var n struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			Kind       string          `json:"sessionUpdate"`
			SessionID  string          `json:"sessionId"`
			ToolCallID string          `json:"toolCallId"`
			Status     string          `json:"status"`
			Content    json.RawMessage `json:"content"`
			State      *struct {
				State      string `json:"state"`
				StopReason string `json:"stopReason"`
			} `json:"state"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &n); err != nil {
		return acpE2EUpdate{}, fmt.Errorf("decode session/update: %w", err)
	}
	u := acpE2EUpdate{
		Kind:            n.Update.Kind,
		SessionID:       n.SessionID,
		UpdateSessionID: n.Update.SessionID,
		ToolCallID:      n.Update.ToolCallID,
		Status:          n.Update.Status,
	}
	if n.Update.State != nil {
		u.State = n.Update.State.State
		u.StopReason = n.Update.State.StopReason
	}
	switch u.Kind {
	case "agent_message_chunk":
		var b acpE2EBlock
		if err := json.Unmarshal(n.Update.Content, &b); err != nil {
			return acpE2EUpdate{}, fmt.Errorf("decode agent_message_chunk content: %w", err)
		}
		u.Text = b.Text
	case "tool_call_update":
		var blocks []acpE2EBlock
		if len(n.Update.Content) > 0 {
			if err := json.Unmarshal(n.Update.Content, &blocks); err != nil {
				return acpE2EUpdate{}, fmt.Errorf("decode tool_call_update content: %w", err)
			}
		}
		var text strings.Builder
		for i := range blocks {
			switch blocks[i].Type {
			case "diff":
				if u.Diff == nil {
					u.Diff = &blocks[i]
				}
			case "text":
				text.WriteString(blocks[i].Text)
			case "content":
				if inner := blocks[i].Content; inner != nil && inner.Type == "text" {
					text.WriteString(inner.Text)
				}
			}
		}
		u.ToolText = text.String()
	}
	return u, nil
}
