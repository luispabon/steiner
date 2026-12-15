package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	acpE2EPromptMarker    = "ACP_E2E_CREATE_HELLO"
	acpE2EFileName        = "hello.txt"
	acpE2EFileBody        = "hello from the scripted model\n"
	acpE2ELeadText        = "I will create hello.txt."
	acpE2EFinalText       = "Created hello.txt."
	acpE2EProtocolVersion = 1
	acpE2EExitTimeout     = 15 * time.Second
)

// TestACPEndToEnd runs the built steiner binary as `steiner acp` over stdio.
// A scripted OpenAI-compatible model answers the prompt with text plus a mutate
// tool call, then with final text. The test checks the ACP exchange, the file on
// disk, stdout framing, and a clean exit after stdin closes.
func TestACPEndToEnd(t *testing.T) {
	bin := buildACPE2EBinary(t)
	provider := newACPE2EProvider(t)
	home := t.TempDir()
	writeACPE2EConfig(t, home, provider.URL)
	useSeededModelsDevCache(t)
	project := t.TempDir()

	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	t.Cleanup(cancel)

	cmd := exec.CommandContext(ctx, bin, "acp")
	cmd.Dir = project
	cmd.Env = acpE2EEnv(home, os.Getenv("XDG_CACHE_HOME"))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatalf("stdin pipe: %v", err)
	}
	// An os.Pipe instead of StdoutPipe keeps Wait from closing the read end
	// while the reader is still draining stdout.
	stdout, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	cmd.Stdout = stdoutW
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	startErr := cmd.Start()
	_ = stdoutW.Close() // the child keeps its own copy; EOF follows its exit
	if startErr != nil {
		_ = stdout.Close()
		t.Fatalf("start steiner acp: %v", startErr)
	}

	exited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(exited)
	}()
	peer := newACPE2EPeer(stdin)
	go func() {
		peer.readLoop(stdout)
		_ = stdout.Close()
	}()
	t.Cleanup(func() {
		cancel()
		<-exited
		if t.Failed() {
			t.Logf("steiner acp stderr:\n%s", stderr.String())
		}
	})

	var initResp struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if err := peer.callInto(ctx, "initialize", map[string]any{
		"protocolVersion":    acpE2EProtocolVersion,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]string{"name": "steiner-e2e", "version": "test"},
	}, &initResp); err != nil {
		t.Fatalf("initialize: %v", err)
	}
	if initResp.ProtocolVersion != acpE2EProtocolVersion {
		t.Errorf("initialize protocolVersion = %d, want %d", initResp.ProtocolVersion, acpE2EProtocolVersion)
	}

	var created struct {
		SessionID string `json:"sessionId"`
	}
	if err := peer.callInto(ctx, "session/new", map[string]any{"cwd": project, "mcpServers": []any{}}, &created); err != nil {
		t.Fatalf("session/new: %v", err)
	}
	if created.SessionID == "" {
		t.Fatal("session/new returned an empty sessionId")
	}

	var prompted struct {
		StopReason string `json:"stopReason"`
	}
	if err := peer.callInto(ctx, "session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt":    []map[string]string{{"type": "text", "text": "Create " + acpE2EFileName + ". " + acpE2EPromptMarker}},
	}, &prompted); err != nil {
		t.Fatalf("session/prompt: %v", err)
	}
	if prompted.StopReason != "end_turn" {
		t.Errorf("stop reason = %q, want end_turn", prompted.StopReason)
	}
	// The protocol does not require updates to precede the prompt response, so
	// wait for the updates the turn must emit.
	if !peer.waitFor(ctx, acpE2ESettled) {
		t.Fatal("stdout closed or timed out before the mutate diff and final agent text arrived")
	}

	updates := peer.snapshot()
	if got := acpE2EAgentText(updates); !strings.Contains(got, acpE2ELeadText) || !strings.Contains(got, acpE2EFinalText) {
		t.Errorf("agent text = %q, want lead %q and final %q", got, acpE2ELeadText, acpE2EFinalText)
	}
	callID, sawCall := acpE2EToolCallID(updates)
	if !sawCall {
		t.Fatal("no tool_call update for the mutate call")
	}
	diffID, diff := acpE2EDiff(updates)
	if diff == nil {
		t.Fatal("no tool_call_update carried diff content")
	}
	if diffID != callID {
		t.Errorf("diff toolCallId = %q, want the tool_call id %q", diffID, callID)
	}
	if filepath.Base(diff.Path) != acpE2EFileName || diff.NewText != acpE2EFileBody {
		t.Errorf("diff = {path %q, newText %q}, want %s with body %q", diff.Path, diff.NewText, acpE2EFileName, acpE2EFileBody)
	}

	got, err := os.ReadFile(filepath.Join(project, acpE2EFileName))
	if err != nil {
		t.Fatalf("read mutated file: %v", err)
	}
	if string(got) != acpE2EFileBody {
		t.Errorf("%s = %q, want %q", acpE2EFileName, got, acpE2EFileBody)
	}

	var listed struct {
		Sessions []acpE2ESessionInfo `json:"sessions"`
	}
	if err := peer.callInto(ctx, "session/list", map[string]any{"cwd": project}, &listed); err != nil {
		t.Fatalf("session/list: %v", err)
	}
	// session/list reports the stored record ID, not the thread ID that
	// session/new returned, so the prompted session is matched on cwd and title.
	if !acpE2EListedProject(listed.Sessions, project) {
		t.Errorf("session/list has no session for %s titled after the prompt: %+v", project, listed.Sessions)
	}
	if _, err := peer.call(ctx, "session/close", map[string]any{"sessionId": created.SessionID}); err != nil {
		t.Fatalf("session/close: %v", err)
	}
	t.Logf("permission requests answered: %d", peer.permissionCount())

	if err := stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	select {
	case <-exited:
	case <-time.After(acpE2EExitTimeout):
		t.Fatalf("steiner acp did not exit within %s of stdin closing", acpE2EExitTimeout)
	}
	if waitErr != nil {
		t.Errorf("steiner acp exit: %v, want exit code 0", waitErr)
	}
	select {
	case <-peer.done:
	case <-time.After(acpE2EExitTimeout):
		t.Fatal("stdout did not reach EOF after steiner acp exited")
	}
	if peer.lineCount() == 0 {
		t.Error("steiner acp wrote no stdout frames")
	}
	for _, err := range peer.problems() {
		t.Error(err)
	}
}

// TestACPEndToEndFrameCheck covers the stdout frame rules the end-to-end test
// relies on, without starting a binary.
func TestACPEndToEndFrameCheck(t *testing.T) {
	const update = `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"s","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hi"}}}}`
	tests := []struct {
		name        string
		line        string
		pending     bool // registers a call waiting on id 1
		wantProblem bool
	}{
		{name: "response to pending call", line: `{"jsonrpc":"2.0","id":1,"result":{}}`, pending: true},
		{name: "response to unknown id", line: `{"jsonrpc":"2.0","id":9,"result":{}}`, wantProblem: true},
		{name: "response without result or error", line: `{"jsonrpc":"2.0","id":1}`, pending: true, wantProblem: true},
		{name: "agent_message_chunk notification", line: update},
		{name: "other notification ignored", line: `{"jsonrpc":"2.0","method":"x/other","params":{}}`},
		{name: "session/update without content", line: `{"jsonrpc":"2.0","method":"session/update","params":{"update":{"sessionUpdate":"agent_message_chunk"}}}`, wantProblem: true},
		{name: "log line", line: "steiner: starting", wantProblem: true},
		{name: "wrong jsonrpc version", line: `{"jsonrpc":"1.0","id":1,"result":{}}`, pending: true, wantProblem: true},
		{name: "no method or id", line: `{"jsonrpc":"2.0","result":{}}`, wantProblem: true},
		{name: "empty line", line: "", wantProblem: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			peer := newACPE2EPeer(io.Discard)
			if tt.pending {
				peer.pending["1"] = make(chan acpE2EFrame, 1)
			}
			peer.handleLine([]byte(tt.line))
			if got := len(peer.problems()); (got > 0) != tt.wantProblem {
				t.Errorf("problems = %v, want a problem: %t", peer.problems(), tt.wantProblem)
			}
		})
	}

	t.Run("unterminated final line", func(t *testing.T) {
		peer := newACPE2EPeer(io.Discard)
		peer.readLoop(strings.NewReader("{\"jsonrpc\":\"2.0\",\"method\":\"x/other\"}\n{\"jsonrpc\""))
		if got := len(peer.problems()); got != 1 {
			t.Errorf("problems = %v, want exactly the partial line", peer.problems())
		}
		if got := peer.lineCount(); got != 1 {
			t.Errorf("lineCount = %d, want 1 complete line counted", got)
		}
	})
}

func acpE2ESettled(updates []acpE2EUpdate) bool {
	_, diff := acpE2EDiff(updates)
	return diff != nil && strings.Contains(acpE2EAgentText(updates), acpE2EFinalText)
}

func acpE2EAgentText(updates []acpE2EUpdate) string {
	var b strings.Builder
	for _, u := range updates {
		if u.Kind == "agent_message_chunk" {
			b.WriteString(u.Text)
		}
	}
	return b.String()
}

func acpE2EToolCallID(updates []acpE2EUpdate) (string, bool) {
	for _, u := range updates {
		if u.Kind == "tool_call" {
			return u.ToolCallID, true
		}
	}
	return "", false
}

// acpE2EDiff returns the first diff block and the tool call it belongs to.
func acpE2EDiff(updates []acpE2EUpdate) (string, *acpE2EBlock) {
	for _, u := range updates {
		if u.Diff != nil {
			return u.ToolCallID, u.Diff
		}
	}
	return "", nil
}

// acpE2EListedProject matches the prompted session by cwd and title prefix.
func acpE2EListedProject(sessions []acpE2ESessionInfo, project string) bool {
	for _, s := range sessions {
		if s.Cwd == project && s.Title != nil && strings.HasPrefix(*s.Title, "Create "+acpE2EFileName) {
			return true
		}
	}
	return false
}
