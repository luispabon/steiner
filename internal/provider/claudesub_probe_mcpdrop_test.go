//go:build claudesub_probe

package provider

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// D3 live probe experiments: E-drop, E-long and E-debug. All three are
// test-only and report measurements as findings. Only harness errors fail the
// experiment.
const (
	claudeSubProbePromptEDrop  = "PROBE-T1EDROP Call the probe_wait tool exactly once with tag E2. Wait for its result and report it. Do not use any other tool."
	claudeSubProbePromptELong  = "PROBE-T1ELONG Call the probe_wait tool exactly once with tag E3. Wait for its result and report it. Do not use any other tool."
	claudeSubProbePromptEDebug = "PROBE-T1EDEBUG Reply with exactly: probe-ok. Do not use tools."

	claudeSubProbeDropResultMarker = "PROBE-MCPDROP-RESULT"
	claudeSubProbeLongResultMarker = "PROBE-MCPLONG-RESULT"

	claudeSubProbeSSEStart    = 2 * time.Second
	claudeSubProbeMCPDropWait = 60 * time.Second
	claudeSubProbeMCPLongHold = 90 * time.Second

	claudeSubProbeWatchPoll      = 100 * time.Millisecond
	claudeSubProbeProxyDialLimit = 5 * time.Second
	claudeSubProbeSlogEntryMax   = 1024
)

// claudeSubProbeSpawnHook lets an experiment rewrite one spawn's argv or child
// environment and the rewritten mcp config before the CLI starts.
type claudeSubProbeSpawnHook func(args, env []string) ([]string, []string, error)

type claudeSubProbeSpawnHookKey struct{}

func claudeSubProbeWithSpawnHook(ctx context.Context, hook claudeSubProbeSpawnHook) context.Context {
	if hook == nil {
		return ctx
	}
	return context.WithValue(ctx, claudeSubProbeSpawnHookKey{}, hook)
}

func claudeSubProbeSpawnHookFromContext(ctx context.Context) claudeSubProbeSpawnHook {
	hook, _ := ctx.Value(claudeSubProbeSpawnHookKey{}).(claudeSubProbeSpawnHook)
	return hook
}

// claudeSubProbeSlogEvent is one captured claude_subscription MCP log line.
type claudeSubProbeSlogEvent struct {
	AtMS         int64  `json:"at_ms"`
	Level        string `json:"level"`
	Message      string `json:"message"`
	ToolUseID    string `json:"tool_use_id,omitempty"`
	Tool         string `json:"tool,omitempty"`
	MCPSessionID string `json:"mcp_session_id,omitempty"`
	Branch       string `json:"branch,omitempty"`
	Kind         string `json:"kind,omitempty"`
}

// claudeSubProbeSlogRecorder records D1 and D2 claude_subscription MCP log
// lines while an experiment runs.
type claudeSubProbeSlogRecorder struct {
	mu     sync.Mutex
	start  time.Time
	events []claudeSubProbeSlogEvent
}

func newClaudeSubProbeSlogRecorder() *claudeSubProbeSlogRecorder {
	return &claudeSubProbeSlogRecorder{start: time.Now()}
}

func (r *claudeSubProbeSlogRecorder) handler() slog.Handler {
	return &claudeSubProbeSlogHandler{rec: r}
}

func (r *claudeSubProbeSlogRecorder) record(record slog.Record, attrs []slog.Attr) {
	if !strings.HasPrefix(record.Message, "claude_subscription mcp ") {
		return
	}
	event := claudeSubProbeSlogEvent{
		AtMS:    time.Since(r.start).Milliseconds(),
		Level:   record.Level.String(),
		Message: record.Message,
	}
	apply := func(attr slog.Attr) {
		value := claudeSubProbeSlogValue(attr.Value)
		switch attr.Key {
		case "tool_use_id":
			event.ToolUseID = value
		case "tool":
			event.Tool = value
		case "mcp_session_id":
			event.MCPSessionID = value
		case "branch":
			event.Branch = value
		case "kind":
			event.Kind = value
		}
	}
	for _, attr := range attrs {
		apply(attr)
	}
	record.Attrs(func(attr slog.Attr) bool {
		apply(attr)
		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events) < claudeSubProbeSlogEntryMax {
		r.events = append(r.events, event)
	}
}

func claudeSubProbeSlogValue(value slog.Value) string {
	if s, ok := value.Any().(string); ok {
		return s
	}
	return fmt.Sprint(value.Any())
}

func (r *claudeSubProbeSlogRecorder) snapshot() []claudeSubProbeSlogEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]claudeSubProbeSlogEvent(nil), r.events...)
}

func (r *claudeSubProbeSlogRecorder) arrivals() []claudeSubProbeSlogEvent {
	var out []claudeSubProbeSlogEvent
	for _, event := range r.snapshot() {
		if event.Message == "claude_subscription mcp tools/call arrived" {
			out = append(out, event)
		}
	}
	return out
}

func (r *claudeSubProbeSlogRecorder) recovered() []claudeSubProbeSlogEvent {
	var out []claudeSubProbeSlogEvent
	for _, event := range r.snapshot() {
		if event.Message == "claude_subscription mcp tool call recovered" {
			out = append(out, event)
		}
	}
	return out
}

type claudeSubProbeSlogHandler struct {
	rec   *claudeSubProbeSlogRecorder
	attrs []slog.Attr
}

func (h *claudeSubProbeSlogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *claudeSubProbeSlogHandler) Handle(_ context.Context, record slog.Record) error {
	h.rec.record(record, h.attrs)
	return nil
}

func (h *claudeSubProbeSlogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clone := *h
	clone.attrs = append(append([]slog.Attr(nil), h.attrs...), attrs...)
	return &clone
}

func (h *claudeSubProbeSlogHandler) WithGroup(string) slog.Handler {
	clone := *h
	return &clone
}

func claudeSubProbeRecordSlog() (*claudeSubProbeSlogRecorder, func()) {
	rec := newClaudeSubProbeSlogRecorder()
	previous := slog.Default()
	slog.SetDefault(slog.New(rec.handler()))
	return rec, func() { slog.SetDefault(previous) }
}

// claudeSubProbeProxy is a probe-owned loopback TCP proxy in front of the
// loopback MCP host. It forwards every accepted connection to target, tracks
// the sockets, and can sever all live proxied connections while keeping the
// listener open for the CLI's retry.
type claudeSubProbeProxy struct {
	target string
	ln     net.Listener

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
	wg     sync.WaitGroup
}

func newClaudeSubProbeProxy(target string) (*claudeSubProbeProxy, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("start probe MCP proxy: %w", err)
	}
	proxy := &claudeSubProbeProxy{target: target, ln: ln, conns: map[net.Conn]struct{}{}}
	proxy.wg.Add(1)
	go proxy.accept()
	return proxy, nil
}

func (p *claudeSubProbeProxy) addr() string { return p.ln.Addr().String() }

func (p *claudeSubProbeProxy) accept() {
	defer p.wg.Done()
	for {
		client, err := p.ln.Accept()
		if err != nil {
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				continue
			}
			return
		}
		p.wg.Add(1)
		go p.serve(client)
	}
}

func (p *claudeSubProbeProxy) serve(client net.Conn) {
	defer p.wg.Done()
	upstream, err := net.DialTimeout("tcp", p.target, claudeSubProbeProxyDialLimit)
	if err != nil {
		_ = client.Close()
		return
	}
	if !p.track(client, upstream) {
		_ = client.Close()
		_ = upstream.Close()
		return
	}
	defer func() {
		p.untrack(client, upstream)
		_ = client.Close()
		_ = upstream.Close()
	}()
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = client.Close()
			_ = upstream.Close()
		})
	}
	var copies sync.WaitGroup
	copies.Add(2)
	go func() {
		defer copies.Done()
		_, _ = io.Copy(upstream, client)
		closeBoth()
	}()
	go func() {
		defer copies.Done()
		_, _ = io.Copy(client, upstream)
		closeBoth()
	}()
	copies.Wait()
}

func (p *claudeSubProbeProxy) track(client, upstream net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false
	}
	p.conns[client] = struct{}{}
	p.conns[upstream] = struct{}{}
	return true
}

func (p *claudeSubProbeProxy) untrack(client, upstream net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.conns, client)
	delete(p.conns, upstream)
}

// sever closes every live proxied connection and returns how many client
// connections it severed. The listener stays open for later connections.
func (p *claudeSubProbeProxy) sever() int {
	p.mu.Lock()
	conns := make([]net.Conn, 0, len(p.conns))
	for conn := range p.conns {
		conns = append(conns, conn)
	}
	p.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
	return len(conns) / 2
}

func (p *claudeSubProbeProxy) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()
	err := p.ln.Close()
	p.sever()
	p.wg.Wait()
	if errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}

// claudeSubProbeProxyConfig starts a proxy to the configured MCP URL and
// rewrites the URL in the probe's mcp config file to point at it.
func claudeSubProbeProxyConfig(path string) (*claudeSubProbeProxy, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read probe mcp config: %w", err)
	}
	var cfg claudeSubMCPConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("decode probe mcp config: %w", err)
	}
	server, ok := cfg.MCPServers[claudeSubMCPServerName]
	if !ok {
		return nil, fmt.Errorf("probe mcp config has no %s server", claudeSubMCPServerName)
	}
	parsed, err := url.Parse(server.URL)
	if err != nil || parsed.Host == "" {
		return nil, fmt.Errorf("probe mcp config url %q is invalid", server.URL)
	}
	proxy, err := newClaudeSubProbeProxy(parsed.Host)
	if err != nil {
		return nil, err
	}
	parsed.Host = proxy.addr()
	server.URL = parsed.String()
	cfg.MCPServers[claudeSubMCPServerName] = server
	rewritten, err := json.Marshal(cfg)
	if err != nil {
		_ = proxy.Close()
		return nil, fmt.Errorf("encode probe mcp config: %w", err)
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		_ = proxy.Close()
		return nil, fmt.Errorf("open probe mcp config dir: %w", err)
	}
	defer root.Close()
	if err := claudeSubMCPReplaceConfig(root, filepath.Base(path), rewritten); err != nil {
		_ = proxy.Close()
		return nil, err
	}
	return proxy, nil
}

func claudeSubProbeStartProxied(ctx context.Context, cfg claudeSubProbeConfig, exp *claudeSubProbeExperimentReport, name, key string, spec claudeSubStartSpec, gatingPrompt string) (*claudeSubProbeProcess, *claudeSubProbeProxy, error) {
	var proxy *claudeSubProbeProxy
	hook := func(args, env []string) ([]string, []string, error) {
		path, ok := claudeSubProbeArgValue(args, "--mcp-config")
		if !ok {
			return nil, nil, errors.New("probe argv is missing --mcp-config")
		}
		started, err := claudeSubProbeProxyConfig(path)
		if err != nil {
			return nil, nil, err
		}
		proxy = started
		return args, env, nil
	}
	process, err := claudeSubProbeStart(claudeSubProbeWithSpawnHook(ctx, hook), cfg, exp, name, key, spec, gatingPrompt)
	if err != nil {
		if proxy != nil {
			_ = proxy.Close()
		}
		return nil, nil, err
	}
	if proxy == nil {
		claudeSubProbeFinish(process)
		return nil, nil, errors.New("probe MCP proxy hook did not run")
	}
	return process, proxy, nil
}

// claudeSubProbeRawStdoutPath is the production raw stdout capture path for a
// probe process key. It mirrors claudeSubStdoutRecorder's naming.
func claudeSubProbeRawStdoutPath(cfg claudeSubProbeConfig, key string) string {
	if cfg.RecorderDir == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(key))
	return filepath.Join(cfg.RecorderDir, fmt.Sprintf("%x.jsonl", digest))
}

func claudeSubProbeReadRawLines(cfg claudeSubProbeConfig, key string) ([]string, error) {
	path := claudeSubProbeRawStdoutPath(cfg, key)
	if path == "" {
		return nil, errors.New("probe raw stdout capture directory is not set")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read probe raw stdout capture: %w", err)
	}
	var lines []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines, nil
}

// claudeSubProbeRawToolResult is one CLI tool_result recorded on stdout.
type claudeSubProbeRawToolResult struct {
	Line      int    `json:"line"`
	ToolUseID string `json:"tool_use_id"`
	IsError   bool   `json:"is_error"`
	Text      string `json:"text,omitempty"`
}

func claudeSubProbeReadRawToolResults(cfg claudeSubProbeConfig, key, id string) ([]claudeSubProbeRawToolResult, error) {
	lines, err := claudeSubProbeReadRawLines(cfg, key)
	if err != nil {
		return nil, err
	}
	return claudeSubProbeToolResultsInLines(lines, id), nil
}

func claudeSubProbeToolResultsInLines(lines []string, id string) []claudeSubProbeRawToolResult {
	var out []claudeSubProbeRawToolResult
	for i, line := range lines {
		var envelope struct {
			Type    string `json:"type"`
			Message *struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &envelope) != nil || envelope.Type != "user" || envelope.Message == nil {
			continue
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ToolUseID string          `json:"tool_use_id"`
			IsError   bool            `json:"is_error"`
			Content   json.RawMessage `json:"content"`
		}
		if json.Unmarshal(envelope.Message.Content, &blocks) != nil {
			continue
		}
		for _, block := range blocks {
			if block.Type != "tool_result" || block.ToolUseID == "" {
				continue
			}
			if id != "" && block.ToolUseID != id {
				continue
			}
			out = append(out, claudeSubProbeRawToolResult{
				Line:      i + 1,
				ToolUseID: block.ToolUseID,
				IsError:   block.IsError,
				Text:      claudeSubProbeToolResultText(block.Content),
			})
		}
	}
	return out
}

func claudeSubProbeToolResultText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var out strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			out.WriteString(block.Text)
		}
	}
	return out.String()
}

func claudeSubProbeToolResultSummary(results []claudeSubProbeRawToolResult) string {
	if len(results) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(results))
	for _, result := range results {
		parts = append(parts, fmt.Sprintf("line=%d is_error=%v text=%q", result.Line, result.IsError, claudeSubProbeExcerpt(result.Text)))
	}
	return fmt.Sprintf("%d [%s]", len(results), strings.Join(parts, "; "))
}

func claudeSubProbeEnvOverride(env []string, values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(env)+len(keys))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if ok {
			if _, override := values[key]; override {
				continue
			}
		}
		out = append(out, entry)
	}
	for _, key := range keys {
		out = append(out, key+"="+values[key])
	}
	return out
}

func claudeSubProbeDebugFiles(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			rel = path
		}
		out = append(out, fmt.Sprintf("%s (%d bytes)", rel, info.Size()))
		return nil
	})
	return out, err
}

func claudeSubProbeValidateRawJSON(lines []string) (parseable, nonJSON int, firstNonJSON string) {
	for i, line := range lines {
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &object); err != nil {
			nonJSON++
			if firstNonJSON == "" {
				firstNonJSON = fmt.Sprintf("line %d: %s", i+1, claudeSubProbeExcerpt(line))
			}
			continue
		}
		parseable++
	}
	return parseable, nonJSON, firstNonJSON
}

func claudeSubProbeSleep(ctx context.Context, wait time.Duration) error {
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// claudeSubProbeWatch polls check until it returns true or timeout elapses. A
// timeout is not an error; it reports whether check became true.
func claudeSubProbeWatch(ctx context.Context, timeout time.Duration, check func() bool) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		if check() {
			return true, nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, nil
		}
		wait := claudeSubProbeWatchPoll
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false, ctx.Err()
		case <-timer.C:
		}
	}
}

// claudeSubProbeHold runs tick every poll interval until duration elapses.
func claudeSubProbeHold(ctx context.Context, duration time.Duration, tick func()) error {
	deadline := time.Now().Add(duration)
	for {
		tick()
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil
		}
		wait := claudeSubProbeWatchPoll
		if remaining < wait {
			wait = remaining
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// claudeSubProbeEDrop severs every proxied MCP connection while the CLI's
// tools/call handler is parked, waits for the CLI's reaction, then resolves the
// call late with a marked result. It measures the CLI's retry identity, any D1
// supersede or replay, and the tool_result the CLI recorded on stdout.
func claudeSubProbeEDrop(ctx context.Context, cfg claudeSubProbeConfig, exp *claudeSubProbeExperimentReport, steps *claudeSubProbeSteps) error {
	logs, restoreLogs := claudeSubProbeRecordSlog()
	defer restoreLogs()

	process, proxy, err := claudeSubProbeStartProxied(ctx, cfg, exp, "sub-agent", "probe-e-drop", claudeSubProbeSubAgentSpec(cfg.Model), "")
	if err != nil {
		return err
	}
	defer func() { _ = proxy.Close() }()
	defer claudeSubProbeFinish(process)

	if _, err := process.beginTurn(claudeSubProbePromptEDrop); err != nil {
		return err
	}
	entry, err := process.pumpUntil(ctx, steps.next(), "tool_use", claudeSubProbeIsToolUse)
	if err != nil {
		return err
	}
	if entry.ToolUseID == "" {
		return errors.New("probe E-drop observed a tool_use without an id")
	}
	exp.Findings = append(exp.Findings, fmt.Sprintf("E-drop tool_use observed at %dms: tool_use_id=%s", entry.AtMS, entry.ToolUseID))
	call := process.sess.beginPendingCall(entry.ToolUseID)
	if call == nil {
		return errors.New("probe MCP registration failed for the observed tool_use")
	}
	process.sampleMCP("tool_use observed")
	if err := claudeSubProbeAwaitMCPHandler(ctx, process, entry.ToolUseID, steps.next()); err != nil {
		return err
	}
	process.sampleMCP("tools/call handler parked")
	if err := claudeSubProbeSleep(ctx, steps.next()); err != nil {
		return err
	}

	arrivalsBefore := len(logs.arrivals())
	recoveredBefore := len(logs.recovered())
	severedAt := process.at()
	severed := proxy.sever()
	exp.Findings = append(exp.Findings, fmt.Sprintf("E-drop severed %d proxied connection(s) at %dms", severed, severedAt))

	// Stop early once the CLI's retry has arrived and the new handler has
	// entered openCall (or the retry uses a different tool_use id). Otherwise
	// wait the full window so a delayed retry is still seen before resolving.
	if _, err := claudeSubProbeWatch(ctx, steps.next(), func() bool {
		arrivals := logs.arrivals()
		if len(arrivals) <= arrivalsBefore {
			return false
		}
		if arrivals[len(arrivals)-1].ToolUseID != entry.ToolUseID {
			return true
		}
		return len(logs.recovered()) > recoveredBefore
	}); err != nil {
		return err
	}
	retryAt := process.at()
	process.sampleMCP("after sever wait")

	baseline, _ := claudeSubProbeReadRawToolResults(cfg, process.key, entry.ToolUseID)
	process.sess.host.resolve(call, claudeSubToolResult{Text: claudeSubProbeDropResultMarker + " the probe resolved this tool call after severing the connection"})
	process.sampleMCP("after resolve")
	resolvedAt := process.at()
	foundAfter, err := claudeSubProbeWatch(ctx, steps.next(), func() bool {
		results, err := claudeSubProbeReadRawToolResults(cfg, process.key, entry.ToolUseID)
		return err == nil && len(results) > len(baseline)
	})
	if err != nil {
		return err
	}
	process.sampleMCP("after resolve wait")
	claudeSubProbeFinish(process)

	arrivals := logs.arrivals()
	ids := make([]string, 0, len(arrivals))
	sessions := make([]string, 0, len(arrivals))
	sameID := len(arrivals) > 0
	for _, arrival := range arrivals {
		ids = append(ids, arrival.ToolUseID)
		sessions = append(sessions, arrival.MCPSessionID)
		if arrival.ToolUseID != entry.ToolUseID {
			sameID = false
		}
	}
	recovered := logs.recovered()
	exp.Findings = append(exp.Findings, fmt.Sprintf("E-drop tools/call arrivals: %d, tool_use_ids=%v, same_as_observed_tool_use=%v, mcp_session_ids=%v", len(arrivals), ids, sameID, sessions))
	exp.Findings = append(exp.Findings, fmt.Sprintf("E-drop retry after sever within %s: new_tools_call_arrivals=%d, new_recovered_events=%d, waited=%dms", claudeSubProbeMCPDropWait, len(arrivals)-arrivalsBefore, len(recovered)-recoveredBefore, retryAt-severedAt))
	if len(recovered) == 0 {
		exp.Findings = append(exp.Findings, "E-drop recovered events: none")
	} else {
		parts := make([]string, 0, len(recovered))
		for _, event := range recovered {
			parts = append(parts, fmt.Sprintf("kind=%s tool_use_id=%s at %dms", event.Kind, event.ToolUseID, event.AtMS))
		}
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-drop recovered events: %d [%s]", len(recovered), strings.Join(parts, "; ")))
	}
	rawResults, rawErr := claudeSubProbeReadRawToolResults(cfg, process.key, entry.ToolUseID)
	if rawErr != nil {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-drop raw stdout capture unavailable: %s", claudeSubProbeErrorString(rawErr)))
	} else {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-drop raw stdout tool_result for %s: %s", entry.ToolUseID, claudeSubProbeToolResultSummary(rawResults)))
	}
	exp.Findings = append(exp.Findings, fmt.Sprintf("E-drop post-resolve raw result observed=%v (resolved at %dms, waited with %s step)", foundAfter, resolvedAt, claudeSubProbeResultTimeout))
	return nil
}

// claudeSubProbeELong holds one parked MCP tool call for 90 s while the host
// processes heartbeats every 20 s, then resolves it. It reports whether the CLI
// kept waiting or wrote a tool_result during the hold.
func claudeSubProbeELong(ctx context.Context, cfg claudeSubProbeConfig, exp *claudeSubProbeExperimentReport, steps *claudeSubProbeSteps) error {
	process, err := claudeSubProbeStart(ctx, cfg, exp, "sub-agent", "probe-e-long", claudeSubProbeSubAgentSpec(cfg.Model), "")
	if err != nil {
		return err
	}
	defer claudeSubProbeFinish(process)
	mark := process.timelineLen()

	if _, err := process.beginTurn(claudeSubProbePromptELong); err != nil {
		return err
	}
	entry, err := process.pumpUntil(ctx, steps.next(), "tool_use", claudeSubProbeIsToolUse)
	if err != nil {
		return err
	}
	if entry.ToolUseID == "" {
		return errors.New("probe E-long observed a tool_use without an id")
	}
	exp.Findings = append(exp.Findings, fmt.Sprintf("E-long tool_use observed at %dms: tool_use_id=%s", entry.AtMS, entry.ToolUseID))
	call := process.sess.beginPendingCall(entry.ToolUseID)
	if call == nil {
		return errors.New("probe MCP registration failed for the observed tool_use")
	}
	process.sampleMCP("tool_use observed")
	if err := claudeSubProbeAwaitMCPHandler(ctx, process, entry.ToolUseID, steps.next()); err != nil {
		return err
	}
	process.sampleMCP("tools/call handler parked")

	hold := steps.next()
	holdStart := time.Now()
	var early *claudeSubProbeRawToolResult
	var earlyAt time.Duration
	if err := claudeSubProbeHold(ctx, hold, func() {
		if early != nil {
			return
		}
		results, err := claudeSubProbeReadRawToolResults(cfg, process.key, entry.ToolUseID)
		if err != nil || len(results) == 0 {
			return
		}
		first := results[0]
		early = &first
		earlyAt = time.Since(holdStart)
	}); err != nil {
		return err
	}
	if early != nil {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-long CLI wrote a tool_result during the %s hold at +%s: is_error=%v text=%q", hold, earlyAt.Round(time.Millisecond), early.IsError, claudeSubProbeExcerpt(early.Text)))
	} else {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-long CLI wrote no tool_result during the %s hold (kept waiting)", hold))
	}
	process.sampleMCP("before resolve after hold")

	baseline, _ := claudeSubProbeReadRawToolResults(cfg, process.key, entry.ToolUseID)
	process.sess.host.resolve(call, claudeSubToolResult{Text: claudeSubProbeLongResultMarker + " the probe resolved this tool call after 90s"})
	process.sampleMCP("after resolve")
	resolvedAt := process.at()
	afterStart := time.Now()
	foundAfter, err := claudeSubProbeWatch(ctx, steps.next(), func() bool {
		results, err := claudeSubProbeReadRawToolResults(cfg, process.key, entry.ToolUseID)
		return err == nil && len(results) > len(baseline)
	})
	if err != nil {
		return err
	}
	if foundAfter {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-long CLI tool_result appeared after resolve at +%s", time.Since(afterStart).Round(time.Millisecond)))
	} else {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-long no new CLI tool_result appeared within %s after resolve", claudeSubProbeResultTimeout))
	}
	process.sampleMCP("after resolve wait")
	claudeSubProbeFinish(process)

	rawResults, rawErr := claudeSubProbeReadRawToolResults(cfg, process.key, entry.ToolUseID)
	if rawErr != nil {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-long raw stdout capture unavailable: %s", claudeSubProbeErrorString(rawErr)))
	} else {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-long raw stdout tool_result for %s: %s", entry.ToolUseID, claudeSubProbeToolResultSummary(rawResults)))
	}
	results := process.resultsAfter(mark)
	if len(results) == 0 {
		exp.Findings = append(exp.Findings, "E-long terminal results: none")
	} else {
		for _, result := range results {
			exp.Findings = append(exp.Findings, fmt.Sprintf("E-long terminal result at %dms (resolved at %dms): subtype=%q terminal_reason=%q is_error=%v", result.AtMS, resolvedAt, result.Subtype, result.TerminalReason, result.IsError != nil && *result.IsError))
		}
	}
	return nil
}

// claudeSubProbeEDebug runs one turn with DEBUG=1 and a private
// CLAUDE_CODE_DEBUG_LOGS_DIR. It reports whether a debug file was written and
// whether the raw stream-json stdout stayed entirely parseable JSON.
func claudeSubProbeEDebug(ctx context.Context, cfg claudeSubProbeConfig, exp *claudeSubProbeExperimentReport, steps *claudeSubProbeSteps) error {
	base := cfg.Root
	cleanup := false
	if base == "" {
		base = os.TempDir()
		cleanup = true
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return fmt.Errorf("create probe debug parent: %w", err)
	}
	debugDir, err := os.MkdirTemp(base, "e-debug-logs-")
	if err != nil {
		return fmt.Errorf("create probe debug directory: %w", err)
	}
	if cleanup {
		defer os.RemoveAll(debugDir) // test fallback outside the kept probe root
	}
	hook := func(args, env []string) ([]string, []string, error) {
		return args, claudeSubProbeEnvOverride(env, map[string]string{
			"DEBUG":                      "1",
			"CLAUDE_CODE_DEBUG_LOGS_DIR": debugDir,
		}), nil
	}
	process, err := claudeSubProbeStart(claudeSubProbeWithSpawnHook(ctx, hook), cfg, exp, "sub-agent", "probe-e-debug", claudeSubProbeSubAgentSpec(cfg.Model), "")
	if err != nil {
		return err
	}
	defer claudeSubProbeFinish(process)

	if err := process.runTurn(ctx, claudeSubProbePromptEDebug, steps.next()); err != nil {
		return err
	}
	claudeSubProbeFinish(process)

	exp.Findings = append(exp.Findings, fmt.Sprintf("E-debug child env set DEBUG=1 and CLAUDE_CODE_DEBUG_LOGS_DIR=%s", debugDir))
	files, filesErr := claudeSubProbeDebugFiles(debugDir)
	if filesErr != nil {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-debug debug directory unreadable: %s", claudeSubProbeErrorString(filesErr)))
	} else if len(files) == 0 {
		exp.Findings = append(exp.Findings, "E-debug debug files written: none")
	} else {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-debug debug files written: %d [%s]", len(files), strings.Join(files, "; ")))
	}
	lines, rawErr := claudeSubProbeReadRawLines(cfg, process.key)
	if rawErr != nil {
		exp.Findings = append(exp.Findings, fmt.Sprintf("E-debug raw stdout capture unavailable: %s", claudeSubProbeErrorString(rawErr)))
		return nil
	}
	parseable, nonJSON, firstNonJSON := claudeSubProbeValidateRawJSON(lines)
	exp.Findings = append(exp.Findings, fmt.Sprintf("E-debug raw stdout lines: %d, parseable JSON objects: %d, non-JSON lines: %d", len(lines), parseable, nonJSON))
	if firstNonJSON != "" {
		exp.Findings = append(exp.Findings, "E-debug first non-JSON stdout line: "+firstNonJSON)
	}
	return nil
}

// TestClaudeSubProbeMCPDropHelpers covers the D3 helpers that do not need a
// live CLI: config rewriting and proxy forwarding, proxy sever, the slog
// recorder, raw tool_result parsing, env override and JSON validation.
func TestClaudeSubProbeMCPDropHelpers(t *testing.T) {
	t.Run("env override", func(t *testing.T) {
		env := claudeSubProbeEnvOverride([]string{"A=1", "DEBUG=0", "CLAUDE_CODE_DEBUG_LOGS_DIR=/old"}, map[string]string{"DEBUG": "1", "CLAUDE_CODE_DEBUG_LOGS_DIR": "/new"})
		joined := strings.Join(env, "\n")
		if strings.Contains(joined, "DEBUG=0") || strings.Contains(joined, "=/old") || !strings.Contains(joined, "DEBUG=1") || !strings.Contains(joined, "=/new") {
			t.Fatalf("env override = %v", env)
		}
	})
	t.Run("raw tool_result shapes", func(t *testing.T) {
		lines := []string{
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"id1","is_error":true,"content":"boom"}]}}`,
			`{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"id1","content":[{"type":"text","text":"fine"}]}]}}`,
			`{"type":"assistant"}`,
		}
		results := claudeSubProbeToolResultsInLines(lines, "id1")
		if len(results) != 2 || !results[0].IsError || results[0].Text != "boom" || results[1].IsError || results[1].Text != "fine" {
			t.Fatalf("tool results = %+v", results)
		}
	})
	t.Run("raw JSON validation", func(t *testing.T) {
		parseable, nonJSON, first := claudeSubProbeValidateRawJSON([]string{`{"type":"result"}`, `not json`})
		if parseable != 1 || nonJSON != 1 || !strings.Contains(first, "line 2") {
			t.Fatalf("validation = %d %d %q", parseable, nonJSON, first)
		}
	})
	t.Run("slog recorder captures arrival and recovered", func(t *testing.T) {
		rec := newClaudeSubProbeSlogRecorder()
		h := rec.handler()
		arrival := slog.NewRecord(time.Time{}, slog.LevelDebug, "claude_subscription mcp tools/call arrived", 0)
		arrival.AddAttrs(slog.String("tool_use_id", "toolu_x"), slog.String("tool", "mcp__steiner__probe_wait"), slog.String("mcp_session_id", "sess-1"))
		_ = h.Handle(context.Background(), arrival)
		record := slog.NewRecord(time.Time{}, slog.LevelWarn, "claude_subscription mcp tool call recovered", 0)
		record.AddAttrs(slog.String("tool_use_id", "toolu_x"), slog.String("kind", "supersede"))
		_ = h.Handle(context.Background(), record)
		if got := rec.arrivals(); len(got) != 1 || got[0].ToolUseID != "toolu_x" || got[0].Tool != "mcp__steiner__probe_wait" || got[0].MCPSessionID != "sess-1" {
			t.Fatalf("arrivals = %+v", got)
		}
		if got := rec.recovered(); len(got) != 1 || got[0].Kind != "supersede" || got[0].ToolUseID != "toolu_x" {
			t.Fatalf("recovered = %+v", got)
		}
	})
	t.Run("proxy rewrites mcp config", func(t *testing.T) {
		target, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		dir := t.TempDir()
		path := filepath.Join(dir, "mcp.json")
		config, err := json.Marshal(claudeSubMCPConfig{MCPServers: map[string]claudeSubMCPServerConfig{
			claudeSubMCPServerName: {Type: "http", URL: "http://" + target.Addr().String() + "/mcp", Headers: map[string]string{"Authorization": "Bearer test"}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, config, 0o600); err != nil {
			t.Fatal(err)
		}
		proxy, err := claudeSubProbeProxyConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		defer proxy.Close()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var rewritten claudeSubMCPConfig
		if err := json.Unmarshal(data, &rewritten); err != nil {
			t.Fatal(err)
		}
		parsed, err := url.Parse(rewritten.MCPServers[claudeSubMCPServerName].URL)
		if err != nil || parsed.Host != proxy.addr() {
			t.Fatalf("rewritten url = %q, want host %s (err %v)", rewritten.MCPServers[claudeSubMCPServerName].URL, proxy.addr(), err)
		}
	})
	t.Run("proxy forwards and severs", func(t *testing.T) {
		target, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer target.Close()
		go func() {
			for {
				conn, err := target.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					buf := make([]byte, 4)
					n, _ := conn.Read(buf)
					if n > 0 {
						_, _ = conn.Write(buf[:n])
					}
				}()
			}
		}()
		proxy, err := newClaudeSubProbeProxy(target.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer proxy.Close()
		client, err := net.Dial("tcp", proxy.addr())
		if err != nil {
			t.Fatal(err)
		}
		defer client.Close()
		if _, err := client.Write([]byte("ping")); err != nil {
			t.Fatal(err)
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(client, buf); err != nil || string(buf) != "ping" {
			t.Fatalf("forwarded = %q err=%v", buf, err)
		}
		if got := proxy.sever(); got < 1 {
			t.Fatalf("severed = %d, want at least 1", got)
		}
	})
}
