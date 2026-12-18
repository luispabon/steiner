package provider

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const claudeSubMCPTestTimeout = 5 * time.Second

// claudeSubMCPBearerTransport adds the host bearer token to every loopback
// request. A zero token adds no header, modelling an unauthenticated client.
type claudeSubMCPBearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t claudeSubMCPBearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if t.token != "" {
		r.Header.Set("Authorization", "Bearer "+t.token)
	}
	return t.base.RoundTrip(r)
}

func claudeSubMCPNewHost(t *testing.T) *claudeSubMCPHost {
	t.Helper()
	h, err := newClaudeSubMCPHost()
	if err != nil {
		t.Fatalf("newClaudeSubMCPHost: %v", err)
	}
	// Keep the shutdown-deadline fallback fast in tests; production defaults to
	// claudeSubShutdownGrace.
	h.shutdownGrace = 100 * time.Millisecond
	t.Cleanup(func() { _ = h.Close() })
	return h
}

func claudeSubMCPConnect(t *testing.T, h *claudeSubMCPHost, token string, opts *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	if opts == nil {
		opts = &mcp.ClientOptions{}
	}
	httpClient := &http.Client{Transport: claudeSubMCPBearerTransport{token: token, base: http.DefaultTransport}}
	tr := &mcp.StreamableClientTransport{Endpoint: h.url, HTTPClient: httpClient}
	client := mcp.NewClient(&mcp.Implementation{Name: "claudesub-test", Version: "1"}, opts)
	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	cs, err := client.Connect(ctx, tr, nil)
	if err != nil {
		t.Fatalf("connect mcp client: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// claudeSubMCPWaitWaiter blocks until the host has a blocked call registered
// for id, so a test can resolve only after the CLI's tools/call arrived.
func claudeSubMCPWaitWaiter(t *testing.T, h *claudeSubMCPHost, id string) {
	t.Helper()
	deadline := time.Now().Add(claudeSubMCPTestTimeout)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		call := h.calls[id]
		waiting := call != nil && call.waiter != nil
		h.mu.Unlock()
		if waiting {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("waiter for %q never registered", id)
}

// claudeSubMCPWaitRetired blocks until the host has retired (removed) the call
// for id after it was cancelled or consumed.
func claudeSubMCPWaitRetired(t *testing.T, h *claudeSubMCPHost, id string) {
	t.Helper()
	deadline := time.Now().Add(claudeSubMCPTestTimeout)
	for time.Now().Before(deadline) {
		h.mu.Lock()
		_, live := h.calls[id]
		h.mu.Unlock()
		if !live {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%q was never retired", id)
}

func claudeSubMCPText(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func claudeSubMCPObjectSchema(properties map[string]any) map[string]any {
	return map[string]any{"type": "object", "properties": properties}
}

func TestClaudeSubMCPRejectsUnauthenticatedClients(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	const body = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`

	resp, err := http.Post(h.url, "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post without token: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("status without token = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}

	req, err := http.NewRequest(http.MethodPost, h.url, strings.NewReader(body))
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer not-the-token")
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("post with wrong token: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Errorf("status with wrong token = %d, want %d", resp2.StatusCode, http.StatusUnauthorized)
	}
}

func TestClaudeSubMCPListsToolsWithExactSchema(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	specs := []ToolSpec{
		{Type: "function", Function: ToolFunctionSpec{
			Name:        "read",
			Description: "Read a file",
			Parameters:  claudeSubMCPObjectSchema(map[string]any{"path": map[string]any{"type": "string"}}),
		}},
		{Type: "function", Function: ToolFunctionSpec{Name: "bash"}},
	}
	h.setTools(specs)
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(res.Tools) != 2 {
		t.Fatalf("tools = %d, want 2", len(res.Tools))
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range res.Tools {
		byName[tool.Name] = tool
	}

	read, ok := byName["read"]
	if !ok {
		t.Fatalf("read tool missing; got %v", byName)
	}
	if read.Description != "Read a file" {
		t.Errorf("read description = %q, want %q", read.Description, "Read a file")
	}
	if !reflect.DeepEqual(read.InputSchema, specs[0].Function.Parameters) {
		t.Errorf("read inputSchema = %#v, want %#v", read.InputSchema, specs[0].Function.Parameters)
	}
	if read.Meta["anthropic/alwaysLoad"] != true {
		t.Errorf("read _meta[anthropic/alwaysLoad] = %#v, want true", read.Meta["anthropic/alwaysLoad"])
	}

	bash, ok := byName["bash"]
	if !ok {
		t.Fatalf("bash tool missing; got %v", byName)
	}
	if !reflect.DeepEqual(bash.InputSchema, map[string]any{"type": "object"}) {
		t.Errorf("bash inputSchema = %#v, want {\"type\":\"object\"}", bash.InputSchema)
	}
	if bash.Meta["anthropic/alwaysLoad"] != true {
		t.Errorf("bash _meta[anthropic/alwaysLoad] = %#v, want true", bash.Meta["anthropic/alwaysLoad"])
	}
}

func TestClaudeSubMCPResolveBeforeCallReturnsImmediately(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	imageData := base64.StdEncoding.EncodeToString([]byte("abc"))
	h.resolve(h.beginCall("toolu_1"), claudeSubToolResult{
		Text:   "hello",
		Images: []ImageBlock{{MediaType: "image/png", Data: imageData}, {MediaType: "image/png", Data: "not base64"}},
	})

	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "read",
		Meta: mcp.Meta{"claudecode/toolUseId": "toolu_1"},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Error("CallTool reported IsError for a stored result")
	}
	if got := claudeSubMCPText(res); got != "hello" {
		t.Errorf("text = %q, want %q", got, "hello")
	}
	var images []*mcp.ImageContent
	for _, c := range res.Content {
		if ic, ok := c.(*mcp.ImageContent); ok {
			images = append(images, ic)
		}
	}
	if len(images) != 1 {
		t.Fatalf("images = %d, want 1 (undecodable image skipped)", len(images))
	}
	if string(images[0].Data) != "abc" {
		t.Errorf("image data = %q, want %q", images[0].Data, "abc")
	}
	if images[0].MIMEType != "image/png" {
		t.Errorf("image mime = %q, want %q", images[0].MIMEType, "image/png")
	}

	h.mu.Lock()
	_, live := h.calls["toolu_1"]
	h.mu.Unlock()
	if live {
		t.Error("consumed call was not retired")
	}
}

func TestClaudeSubMCPResolveAfterCallBlocksUntilResult(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	results := make(chan *mcp.CallToolResult, 1)
	errs := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_2"},
		})
		if err != nil {
			errs <- err
			return
		}
		results <- res
	}()

	claudeSubMCPWaitWaiter(t, h, "toolu_2")
	select {
	case res := <-results:
		t.Fatalf("CallTool returned %q before resolve", claudeSubMCPText(res))
	case err := <-errs:
		t.Fatalf("CallTool failed before resolve: %v", err)
	case <-time.After(50 * time.Millisecond):
	}

	h.resolve(h.beginCall("toolu_2"), claudeSubToolResult{Text: "world"})
	select {
	case res := <-results:
		if got := claudeSubMCPText(res); got != "world" {
			t.Errorf("text = %q, want %q", got, "world")
		}
	case err := <-errs:
		t.Fatalf("CallTool after resolve: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("CallTool did not return after resolve")
	}
}

type claudeSubMCPProgressCollector struct {
	ch chan *mcp.ProgressNotificationParams
}

func (c *claudeSubMCPProgressCollector) handler(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
	select {
	case c.ch <- req.Params:
	default:
	}
}

func TestClaudeSubMCPEmitsProgressHeartbeatsWhileWaiting(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.heartbeat = 25 * time.Millisecond
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})

	collector := &claudeSubMCPProgressCollector{ch: make(chan *mcp.ProgressNotificationParams, 4)}
	cs := claudeSubMCPConnect(t, h, h.token, &mcp.ClientOptions{ProgressNotificationHandler: collector.handler})

	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	results := make(chan *mcp.CallToolResult, 1)
	errs := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_3", "progressToken": "tok-3"},
		})
		if err != nil {
			errs <- err
			return
		}
		results <- res
	}()

	select {
	case params := <-collector.ch:
		if params.Message != "steiner is running the tool" {
			t.Errorf("progress message = %q, want %q", params.Message, "steiner is running the tool")
		}
		if params.Progress <= 0 {
			t.Errorf("progress = %v, want > 0", params.Progress)
		}
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("no progress notification while the call waited")
	}

	h.resolve(h.beginCall("toolu_3"), claudeSubToolResult{Text: "done"})
	select {
	case res := <-results:
		if got := claudeSubMCPText(res); got != "done" {
			t.Errorf("text = %q, want %q", got, "done")
		}
	case err := <-errs:
		t.Fatalf("CallTool: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("CallTool did not return after resolve")
	}
}

func TestClaudeSubMCPCancelAllReleasesBlockedCall(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	results := make(chan *mcp.CallToolResult, 1)
	errs := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_4"},
		})
		if err != nil {
			errs <- err
			return
		}
		results <- res
	}()

	claudeSubMCPWaitWaiter(t, h, "toolu_4")
	h.cancelAll()

	select {
	case res := <-results:
		if !res.IsError {
			t.Error("cancelled call result IsError = false, want true")
		}
		if got := claudeSubMCPText(res); got != "tool call cancelled" {
			t.Errorf("cancelled call text = %q, want %q", got, "tool call cancelled")
		}
	case err := <-errs:
		t.Fatalf("cancelled CallTool error: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("cancelAll did not release the blocked call")
	}
}

func TestClaudeSubMCPCloseReleasesBlockedCall(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	results := make(chan *mcp.CallToolResult, 1)
	errs := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_5"},
		})
		if err != nil {
			errs <- err
			return
		}
		results <- res
	}()

	claudeSubMCPWaitWaiter(t, h, "toolu_5")
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	select {
	case res := <-results:
		if !res.IsError {
			t.Error("closed call result IsError = false, want true")
		}
	case err := <-errs:
		t.Fatalf("closed CallTool error: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("Close did not release the blocked call")
	}
}

func TestClaudeSubMCPToolNameRoundTrip(t *testing.T) {
	if got := claudeSubToolName("read"); got != "read" {
		t.Errorf("claudeSubToolName(read) = %q, want %q", got, "read")
	}

	long := strings.Repeat("a", 100)
	short := claudeSubToolName(long)
	if short == long {
		t.Fatalf("long name was not shortened")
	}
	if len(claudeSubToolPrefix)+len(short) > 64 {
		t.Errorf("published name length = %d, want <= 64", len(claudeSubToolPrefix)+len(short))
	}

	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{
		{Function: ToolFunctionSpec{Name: long, Parameters: claudeSubMCPObjectSchema(nil)}},
		{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}},
	})
	if got := h.steinerToolName(claudeSubToolPrefix + short); got != long {
		t.Errorf("steinerToolName(shortened) = %q, want %q", got, long)
	}
	if got := h.steinerToolName(claudeSubToolPrefix + "read"); got != "read" {
		t.Errorf("steinerToolName(read) = %q, want %q", got, "read")
	}
}

func TestClaudeSubMCPWriteConfig(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}

	path, err := h.writeConfig(dir)
	if err != nil {
		t.Fatalf("writeConfig: %v", err)
	}
	if path != filepath.Join(dir, "mcp.json") {
		t.Errorf("path = %q, want %q", path, filepath.Join(dir, "mcp.json"))
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	// Windows synthesizes mode bits from file attributes, so only Unix reports 0600.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("config mode = %v, want 0o600", info.Mode().Perm())
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	want := claudeSubMCPWantConfig(h)
	if string(data) != want {
		t.Errorf("config JSON = %s, want %s", data, want)
	}
}

func claudeSubMCPWantConfig(h *claudeSubMCPHost) string {
	return fmt.Sprintf(`{"mcpServers":{"steiner":{"type":"http","url":%q,"headers":{"Authorization":"Bearer %s"}}}}`, h.url, h.token)
}

func TestClaudeSubMCPSupersedeWhileParkedNewRequestWins(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	first := make(chan *mcp.CallToolResult, 1)
	firstErr := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_dup"},
		})
		if err != nil {
			firstErr <- err
			return
		}
		first <- res
	}()
	claudeSubMCPWaitWaiter(t, h, "toolu_dup")

	second := make(chan *mcp.CallToolResult, 1)
	secondErr := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_dup"},
		})
		if err != nil {
			secondErr <- err
			return
		}
		second <- res
	}()

	// The new request supersedes the parked handler, which returns cancelled.
	select {
	case res := <-first:
		if !res.IsError {
			t.Error("superseded first result IsError = false, want true")
		}
		if got := claudeSubMCPText(res); got != "tool call cancelled" {
			t.Errorf("superseded first text = %q, want %q", got, "tool call cancelled")
		}
	case err := <-firstErr:
		t.Fatalf("first CallTool: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("second request did not supersede the parked call")
	}

	h.resolve(h.beginCall("toolu_dup"), claudeSubToolResult{Text: "fresh"})
	select {
	case res := <-second:
		if res.IsError {
			t.Error("new request result IsError = true, want false")
		}
		if got := claudeSubMCPText(res); got != "fresh" {
			t.Errorf("new request text = %q, want %q", got, "fresh")
		}
	case err := <-secondErr:
		t.Fatalf("second CallTool: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("resolve did not release the superseding call")
	}
}

func TestClaudeSubMCPSupersedeThenCancelAllReleasesNewHandler(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	first := make(chan *mcp.CallToolResult, 1)
	firstErr := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_dup_cancel"},
		})
		if err != nil {
			firstErr <- err
			return
		}
		first <- res
	}()
	claudeSubMCPWaitWaiter(t, h, "toolu_dup_cancel")

	second := make(chan *mcp.CallToolResult, 1)
	secondErr := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_dup_cancel"},
		})
		if err != nil {
			secondErr <- err
			return
		}
		second <- res
	}()
	select {
	case res := <-first:
		if got := claudeSubMCPText(res); got != "tool call cancelled" {
			t.Errorf("superseded first text = %q, want %q", got, "tool call cancelled")
		}
	case err := <-firstErr:
		t.Fatalf("first CallTool: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("second request did not supersede the parked call")
	}

	h.cancelAll()
	select {
	case res := <-second:
		if !res.IsError {
			t.Error("cancelled new result IsError = false, want true")
		}
		if got := claudeSubMCPText(res); got != "tool call cancelled" {
			t.Errorf("cancelled new text = %q, want %q", got, "tool call cancelled")
		}
	case err := <-secondErr:
		t.Fatalf("second CallTool: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("cancelAll did not release the superseding call")
	}
}

func TestClaudeSubMCPLateResolveAfterCancelIsDiscarded(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	call := h.beginCall("toolu_cancel")
	ctx, cancel := context.WithTimeout(context.Background(), claudeSubMCPTestTimeout)
	defer cancel()
	firstErr := make(chan error, 1)
	go func() {
		_, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_cancel"},
		})
		firstErr <- err
	}()
	claudeSubMCPWaitWaiter(t, h, "toolu_cancel")
	cancel()
	select {
	case <-firstErr:
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("cancelled call did not return")
	}
	claudeSubMCPWaitRetired(t, h, "toolu_cancel")

	// A late result on the cancelled handle must not be stored or revive the id.
	h.resolve(call, claudeSubToolResult{Text: "stale"})
	h.mu.Lock()
	_, live := h.calls["toolu_cancel"]
	h.mu.Unlock()
	if live {
		t.Fatal("late resolve revived a cancelled id")
	}
}

// TestClaudeSubMCPSupersedeAfterResolveClaimsOnce pins the window where resolve
// has stored the result and released the waiter, but the original handler has
// not consumed it yet: the new request supersedes it, claims the result, and
// the old handler cannot claim it afterward. It drives the real openCall and
// claimResult transitions deterministically.
func TestClaudeSubMCPSupersedeAfterResolveClaimsOnce(t *testing.T) {
	h := claudeSubMCPNewHost(t)

	call := h.beginCall("toolu_win")
	first := h.openCall("toolu_win")
	if first.state != claudeSubCallAcquired || first.call != call || first.waiter == nil {
		t.Fatalf("first openCall = %+v, want the registered call and a waiter", first)
	}

	// resolve stores the result and releases the waiter, but the first handler
	// has not called claimResult yet.
	h.resolve(call, claudeSubToolResult{Text: "original"})

	second := h.openCall("toolu_win")
	if second.state != claudeSubCallAcquired || second.call != call || second.waiter != nil {
		t.Fatalf("second openCall = %+v, want a pre-resolved call with no waiter", second)
	}
	if second.gen == first.gen {
		t.Fatal("supersede did not advance the generation")
	}

	if r, ok := h.claimResult(call, first.gen); ok {
		t.Fatalf("stale first handler claimed %+v, want refusal", r)
	}
	got, ok := h.claimResult(call, second.gen)
	if !ok {
		t.Fatal("superseding handler lost the resolved result")
	}
	if got.Text != "original" {
		t.Errorf("claimed text = %q, want %q", got.Text, "original")
	}
	if replay := h.openCall("toolu_win"); replay.state != claudeSubCallReplay || replay.replay == nil || replay.replay.Text != "original" {
		t.Fatalf("replay openCall = %+v, want the kept original result", replay)
	}
}

// TestClaudeSubMCPBoundedStateSurvivesCapacityPressure proves the cancel/late
// result protection does not depend on a fixed-capacity terminal set: after far
// more cancellations than the old tombstone bound, a cancelled id still cannot
// receive a late result, the live call set stays empty, and reusing the raw id
// allocates a fresh call the retired handle cannot touch.
func TestClaudeSubMCPBoundedStateSurvivesCapacityPressure(t *testing.T) {
	h := claudeSubMCPNewHost(t)

	cancelled := h.beginCall("toolu_reuse")
	h.cancelCall(cancelled, cancelled.gen)

	for i := 0; i < 2048; i++ {
		call := h.beginCall(fmt.Sprintf("toolu_flood_%d", i))
		h.cancelCall(call, call.gen)
	}
	h.mu.Lock()
	live := len(h.calls)
	h.mu.Unlock()
	if live != 0 {
		t.Fatalf("live calls after cancellations = %d, want 0 (state is not bounded)", live)
	}

	// A late result on the retired handle is discarded.
	h.resolve(cancelled, claudeSubToolResult{Text: "stale"})
	h.mu.Lock()
	_, revived := h.calls["toolu_reuse"]
	h.mu.Unlock()
	if revived {
		t.Fatal("late resolve revived a cancelled id")
	}

	// Reusing the raw id allocates a fresh call; the retired handle cannot reach
	// it even though the raw id string is the same.
	reused := h.beginCall("toolu_reuse")
	if reused == cancelled {
		t.Fatal("reused id returned the retired call")
	}
	opened := h.openCall("toolu_reuse")
	if opened.state != claudeSubCallAcquired || opened.call != reused || opened.waiter == nil {
		t.Fatalf("reused openCall = %+v, want the fresh call and a waiter", opened)
	}
	h.resolve(cancelled, claudeSubToolResult{Text: "still stale"})
	h.mu.Lock()
	stale := opened.call.result != nil
	h.mu.Unlock()
	if stale {
		t.Fatal("reused id received a stale result from the retired handle")
	}

	// A resolve on the reused handle still works normally.
	h.resolve(reused, claudeSubToolResult{Text: "fresh"})
	r, ok := h.claimResult(opened.call, opened.gen)
	if !ok || r.Text != "fresh" {
		t.Fatalf("reused claimResult = (%q, %v), want (fresh, true)", r.Text, ok)
	}
	h.mu.Lock()
	left := len(h.calls)
	h.mu.Unlock()
	if left != 0 {
		t.Fatalf("live calls after reuse = %d, want 0", left)
	}
}

func TestClaudeSubMCPConcurrentCallsResolveIndependently(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	const n = 8
	results := make([]chan *mcp.CallToolResult, n)
	errs := make([]chan error, n)
	for i := 0; i < n; i++ {
		results[i] = make(chan *mcp.CallToolResult, 1)
		errs[i] = make(chan error, 1)
		go func(i int) {
			id := fmt.Sprintf("toolu_c%d", i)
			res, err := cs.CallTool(ctx, &mcp.CallToolParams{
				Name: "read",
				Meta: mcp.Meta{"claudecode/toolUseId": id},
			})
			if err != nil {
				errs[i] <- err
				return
			}
			results[i] <- res
		}(i)
	}
	for i := 0; i < n; i++ {
		claudeSubMCPWaitWaiter(t, h, fmt.Sprintf("toolu_c%d", i))
	}
	for _, i := range []int{5, 1, 7, 3, 0, 6, 2, 4} {
		h.resolve(h.beginCall(fmt.Sprintf("toolu_c%d", i)), claudeSubToolResult{Text: fmt.Sprintf("r%d", i)})
	}
	for i := 0; i < n; i++ {
		select {
		case res := <-results[i]:
			if got, want := claudeSubMCPText(res), fmt.Sprintf("r%d", i); got != want {
				t.Errorf("call %d text = %q, want %q", i, got, want)
			}
		case err := <-errs[i]:
			t.Errorf("call %d: %v", i, err)
		case <-time.After(claudeSubMCPTestTimeout):
			t.Fatalf("call %d did not return", i)
		}
	}
}

func TestClaudeSubMCPCloseForceClosesStandaloneSSE(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	httpClient := &http.Client{Transport: claudeSubMCPBearerTransport{token: h.token, base: http.DefaultTransport}}
	tr := &mcp.StreamableClientTransport{Endpoint: h.url, HTTPClient: httpClient, MaxRetries: -1}
	client := mcp.NewClient(&mcp.Implementation{Name: "claudesub-test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	cs, err := client.Connect(ctx, tr, nil)
	if err != nil {
		t.Fatalf("connect mcp client: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	// The default client holds a standalone SSE stream open, so Shutdown cannot
	// complete until Close's deadline fallback force-closes the connection.
	waited := make(chan struct{})
	go func() {
		_ = cs.Wait()
		close(waited)
	}()

	start := time.Now()
	if err := h.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if elapsed := time.Since(start); elapsed < h.shutdownGrace {
		t.Errorf("Close returned after %v, before the %v shutdown grace; the standalone SSE stream was not held open", elapsed, h.shutdownGrace)
	}
	select {
	case <-waited:
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("standalone SSE stream was not force-closed")
	}
}

func TestClaudeSubMCPWriteConfigReplacesPermissiveFile(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	path := filepath.Join(dir, "mcp.json")
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatalf("chmod seed: %v", err)
	}

	got, err := h.writeConfig(dir)
	if err != nil {
		t.Fatalf("writeConfig: %v", err)
	}
	if got != path {
		t.Errorf("path = %q, want %q", got, path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat config: %v", err)
	}
	// Windows synthesizes mode bits from file attributes, so only Unix reports 0600.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("config mode = %v, want 0o600", info.Mode().Perm())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	if want := claudeSubMCPWantConfig(h); string(data) != want {
		t.Errorf("config JSON = %s, want %s", data, want)
	}
}

func TestClaudeSubMCPWriteConfigRejectsSymlink(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	target := filepath.Join(t.TempDir(), "target.json")
	if err := os.WriteFile(target, []byte("secret-target"), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	link := filepath.Join(dir, "mcp.json")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	got, err := h.writeConfig(dir)
	if err == nil {
		t.Fatalf("writeConfig through a symlink succeeded with %q, want an error", got)
	}
	if strings.Contains(err.Error(), h.token) {
		t.Error("symlink rejection error leaked the bearer token")
	}
	data, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read target: %v", err)
	}
	if string(data) != "secret-target" {
		t.Errorf("symlink target was modified: %q", data)
	}
	info, err := os.Lstat(link)
	if err != nil {
		t.Fatalf("lstat link: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Error("symlink was replaced by writeConfig")
	}
}

func TestClaudeSubMCPWriteConfigRejectsNonRegularFile(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("chmod dir: %v", err)
	}
	if err := os.Mkdir(filepath.Join(dir, "mcp.json"), 0o700); err != nil {
		t.Fatalf("mkdir config path: %v", err)
	}

	if _, err := h.writeConfig(dir); err == nil {
		t.Error("writeConfig over a directory succeeded, want an error")
	}
}

// TestClaudeSubMCPWriteConfigStaysInOpenedRoot replaces the config directory
// path with a symlink after opening it as a Root and checks the config still
// lands in the directory the Root pinned, never in the symlink target. It
// exercises the same root-relative inspect/temp/rename path writeConfig uses.
func TestClaudeSubMCPWriteConfigStaysInOpenedRoot(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "cfg")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir cfg: %v", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer root.Close()

	attacker := filepath.Join(parent, "attacker")
	if err := os.Mkdir(attacker, 0o700); err != nil {
		t.Fatalf("mkdir attacker: %v", err)
	}
	moved := filepath.Join(parent, "cfg-moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Skipf("directory rename unavailable: %v", err)
	}
	if err := os.Symlink(attacker, dir); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if err := claudeSubMCPReplaceConfig(root, "mcp.json", []byte("{}")); err != nil {
		t.Fatalf("replace config: %v", err)
	}
	if _, err := os.Stat(filepath.Join(moved, "mcp.json")); err != nil {
		t.Errorf("config not written into the opened root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(attacker, "mcp.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("config escaped the opened root into the symlink target (stat err = %v)", err)
	}
}

// TestClaudeSubMCPResolveRejectsForeignHandle proves resolve only accepts a call
// this host currently owns: a handle allocated by another host must be ignored
// and must not release this host's waiting handler.
func TestClaudeSubMCPResolveRejectsForeignHandle(t *testing.T) {
	a := claudeSubMCPNewHost(t)
	a.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}})
	cs := claudeSubMCPConnect(t, a, a.token, nil)

	callA := a.beginCall("toolu_shared")
	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	results := make(chan *mcp.CallToolResult, 1)
	errs := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "read",
			Meta: mcp.Meta{"claudecode/toolUseId": "toolu_shared"},
		})
		if err != nil {
			errs <- err
			return
		}
		results <- res
	}()
	claudeSubMCPWaitWaiter(t, a, "toolu_shared")

	// A second host does not own A's call; resolving it there must be a no-op.
	b := claudeSubMCPNewHost(t)
	b.resolve(callA, claudeSubToolResult{Text: "foreign"})
	select {
	case res := <-results:
		t.Fatalf("foreign resolve released host A's call with %q", claudeSubMCPText(res))
	case err := <-errs:
		t.Fatalf("foreign resolve failed host A's call: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	a.mu.Lock()
	_, live := a.calls["toolu_shared"]
	hasResult := callA.result != nil
	a.mu.Unlock()
	if !live || hasResult {
		t.Fatalf("foreign resolve mutated host A's call (live=%v, result=%v)", live, hasResult)
	}

	// Host A's own resolve still delivers the result.
	a.resolve(callA, claudeSubToolResult{Text: "local"})
	select {
	case res := <-results:
		if got := claudeSubMCPText(res); got != "local" {
			t.Errorf("text = %q, want %q", got, "local")
		}
	case err := <-errs:
		t.Fatalf("CallTool after host A resolve: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("host A resolve did not release the call")
	}
}

func TestClaudeSubMCPPublishedToolSchema(t *testing.T) {
	cases := []struct {
		name    string
		params  map[string]any
		wantErr bool
	}{
		{name: "nil defaults to object"},
		{name: "empty map gets object type", params: map[string]any{}},
		{name: "missing type gets object type", params: map[string]any{"properties": map[string]any{"path": map[string]any{"type": "string"}}}},
		{name: "explicit object kept", params: claudeSubMCPObjectSchema(nil)},
		{name: "string type rejected", params: map[string]any{"type": "string"}, wantErr: true},
		{name: "null type rejected", params: map[string]any{"type": nil}, wantErr: true},
		{name: "unmarshalable schema rejected", params: map[string]any{"default": func() {}}, wantErr: true},
		{name: "invalid x-mcp-header rejected", params: map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "object", "x-mcp-header": "X-A"}}}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, hadType := tc.params["type"]
			tool, err := claudeSubPublishedTool(ToolSpec{Function: ToolFunctionSpec{Name: "read", Parameters: tc.params}})
			if _, has := tc.params["type"]; has != hadType {
				t.Fatal("input schema was mutated")
			}
			if tc.wantErr {
				if err == nil {
					t.Fatal("err = nil, want an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("claudeSubPublishedTool: %v", err)
			}
			schema, ok := tool.InputSchema.(map[string]any)
			if !ok || schema["type"] != "object" {
				t.Fatalf("input schema = %#v, want type object", tool.InputSchema)
			}
		})
	}
}

func TestClaudeSubMCPSetToolsFailureKeepsPublishedSet(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	if err := h.setTools(nil); err != nil {
		t.Fatalf("setTools(nil): %v", err)
	}
	if err := h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}}); err != nil {
		t.Fatalf("setTools(read): %v", err)
	}
	h.mu.Lock()
	before := h.toolKey
	h.mu.Unlock()

	// The valid spec comes after the bad one; nothing from this set may publish.
	err := h.setTools([]ToolSpec{
		{Function: ToolFunctionSpec{Name: "write", Parameters: map[string]any{"type": "string"}}},
		{Function: ToolFunctionSpec{Name: "grep", Parameters: claudeSubMCPObjectSchema(nil)}},
	})
	if err == nil {
		t.Fatal("setTools with a string-typed schema: err = nil, want an error")
	}
	h.mu.Lock()
	key, names := h.toolKey, h.names
	h.mu.Unlock()
	if key != before {
		t.Error("toolKey changed after a failed setTools")
	}
	if len(names) != 1 || names["read"] != "read" {
		t.Errorf("names = %v, want only the previously published read tool", names)
	}
}

func TestClaudeSubMCPRepeatedClaimedCallReplaysResult(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	if err := h.setTools([]ToolSpec{{Function: ToolFunctionSpec{Name: "read", Parameters: claudeSubMCPObjectSchema(nil)}}}); err != nil {
		t.Fatalf("setTools: %v", err)
	}
	cs := claudeSubMCPConnect(t, h, h.token, nil)

	ctx, cancel := context.WithTimeout(t.Context(), claudeSubMCPTestTimeout)
	defer cancel()
	params := &mcp.CallToolParams{
		Name: "read",
		Meta: mcp.Meta{"claudecode/toolUseId": "toolu_done"},
	}
	first := make(chan *mcp.CallToolResult, 1)
	firstErr := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, params)
		if err != nil {
			firstErr <- err
			return
		}
		first <- res
	}()
	claudeSubMCPWaitWaiter(t, h, "toolu_done")
	h.resolve(h.beginCall("toolu_done"), claudeSubToolResult{Text: "done"})
	select {
	case res := <-first:
		if got := claudeSubMCPText(res); got != "done" {
			t.Fatalf("first text = %q, want done", got)
		}
	case err := <-firstErr:
		t.Fatalf("first CallTool: %v", err)
	case <-time.After(claudeSubMCPTestTimeout):
		t.Fatal("resolve did not release the first call")
	}

	repeat, err := cs.CallTool(ctx, params)
	if err != nil {
		t.Fatalf("repeat CallTool: %v", err)
	}
	if repeat.IsError {
		t.Error("repeat result IsError = true, want false (replayed result)")
	}
	if got := claudeSubMCPText(repeat); got != "done" {
		t.Errorf("repeat text = %q, want %q", got, "done")
	}
}

func TestClaudeSubMCPRetiredIDsAreBounded(t *testing.T) {
	h := claudeSubMCPNewHost(t)
	for i := 0; i <= claudeSubRetiredMax; i++ {
		call := h.beginCall(fmt.Sprintf("toolu_retired_%d", i))
		h.cancelCall(call, call.gen)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.retired) != claudeSubRetiredMax || len(h.retiredOrder) != claudeSubRetiredMax {
		t.Fatalf("retired = %d ids, order = %d, want %d each", len(h.retired), len(h.retiredOrder), claudeSubRetiredMax)
	}
	if _, ok := h.retired["toolu_retired_0"]; ok {
		t.Error("oldest retired id is still remembered")
	}
	if _, ok := h.retired[fmt.Sprintf("toolu_retired_%d", claudeSubRetiredMax)]; !ok {
		t.Error("newest retired id was not remembered")
	}
}

func claudeSubMCPSignalled(c chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func TestClaudeSubMCPSettle(t *testing.T) {
	cases := []struct {
		name       string
		callFirst  bool // tools/call opens the call before beginCall registers the id
		announce   bool // beginCall registers the id
		wantFailed bool
	}{
		{name: "early call for an announced id is kept", callFirst: true, announce: true},
		{name: "announced id with a later call is kept", announce: true},
		{name: "call for a never announced id is failed", callFirst: true, wantFailed: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := claudeSubMCPNewHost(t)
			const id = "toolu_settle"
			var (
				call   *claudeSubCall
				waiter chan struct{}
				gen    uint64
			)
			open := func() {
				opened := h.openCall(id)
				if opened.state != claudeSubCallAcquired {
					t.Fatalf("openCall state = %v, want acquired", opened.state)
				}
				call, waiter, gen = opened.call, opened.waiter, opened.gen
			}
			if tc.callFirst {
				open()
			}
			if tc.announce {
				h.beginCall(id)
			}
			if !tc.callFirst {
				open()
			}

			h.settle()
			if got := claudeSubMCPSignalled(waiter); got != tc.wantFailed {
				t.Fatalf("waiter settled = %v, want %v", got, tc.wantFailed)
			}
			if tc.wantFailed {
				r, ok := h.claimResult(call, gen)
				if !ok || !r.IsError {
					t.Fatalf("claimResult = (%+v, %v), want an error result", r, ok)
				}
				if opened := h.openCall(id); opened.state != claudeSubCallRetired {
					t.Fatalf("openCall after failure = %v, want retired", opened.state)
				}
				return
			}
			h.resolve(call, claudeSubToolResult{Text: "ok"})
			r, ok := h.claimResult(call, gen)
			if !ok || r.Text != "ok" {
				t.Fatalf("claimResult = (%+v, %v), want (ok, true)", r, ok)
			}
		})
	}
}
