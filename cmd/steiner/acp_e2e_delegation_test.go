package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	acpE2EDelegatePromptMarker = "ACP_E2E_DELEGATE_PARENT"
	acpE2EDelegateChildMarker  = "ACP_E2E_DELEGATE_CHILD"
	acpE2EDelegateCallID       = "call_delegate_failure"
	acpE2EDelegateLeadText     = "Delegating the failure check."
	acpE2EDelegateFinalText    = "Delegation failure observed."
	acpE2EDelegateMaxAttempts  = 2
)

type acpE2EFailureMode int

const (
	acpE2EFailureQuota acpE2EFailureMode = iota
	acpE2EFailureTruncated
)

// TestACPDelegateFailure drives the real steiner acp binary through async
// sub-agent delegation where the child's provider request fails. A quota 429
// is attempted once, while a truncated SSE stream is retried up to the
// configured max_attempts. Both cases must announce the child running, settle
// it idle with an error, fail the parent delegation tool call, and finish the
// parent prompt normally.
func TestACPDelegateFailure(t *testing.T) {
	bin := buildACPE2EBinary(t)
	tests := []struct {
		name         string
		mode         acpE2EFailureMode
		wantAttempts int64
		wantFailure  string
	}{
		{name: "provider quota", mode: acpE2EFailureQuota, wantAttempts: 1, wantFailure: "provider quota exhausted"},
		{name: "retry exhaustion", mode: acpE2EFailureTruncated, wantAttempts: acpE2EDelegateMaxAttempts, wantFailure: "unexpected EOF"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := t.TempDir()
			home := t.TempDir()
			provider, childAttempts := newACPE2EDelegationProvider(t, tt.mode)
			writeACPE2EConfigWith(t, home, provider.URL, acpE2EConfigOptions{
				subAgents:        true,
				retryMaxAttempts: acpE2EDelegateMaxAttempts,
			})
			useSeededModelsDevCache(t)

			proc := startACPE2EProcess(t, bin, project, home)
			peer := proc.peer
			var initResp struct {
				ProtocolVersion int `json:"protocolVersion"`
			}
			if err := peer.callInto(proc.ctx, "initialize", map[string]any{
				"protocolVersion":    acpE2EProtocolVersion,
				"clientCapabilities": map[string]any{"subagents": map[string]any{}},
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
			if err := peer.callInto(proc.ctx, "session/new", map[string]any{"cwd": project, "mcpServers": []any{}}, &created); err != nil {
				t.Fatalf("session/new: %v", err)
			}
			if created.SessionID == "" {
				t.Fatal("session/new returned an empty sessionId")
			}

			var prompted struct {
				StopReason string `json:"stopReason"`
			}
			if err := peer.callInto(proc.ctx, "session/prompt", map[string]any{
				"sessionId": created.SessionID,
				"prompt":    []map[string]string{{"type": "text", "text": "Delegate a sanity check. " + acpE2EDelegatePromptMarker}},
			}, &prompted); err != nil {
				t.Fatalf("session/prompt: %v", err)
			}
			if prompted.StopReason != "end_turn" {
				t.Errorf("stop reason = %q, want end_turn", prompted.StopReason)
			}

			waitCtx, cancelWait := context.WithTimeout(proc.ctx, 30*time.Second)
			settled := peer.waitFor(waitCtx, func(updates []acpE2EUpdate) bool {
				return acpE2EDelegateSettled(updates, created.SessionID, tt.wantFailure)
			})
			cancelWait()
			if !settled {
				t.Fatalf("stdout closed or timed out before the delegation failure updates arrived: attempts=%d updates=%+v problems=%v", childAttempts.Load(), peer.snapshot(), peer.problems())
			}

			if got := childAttempts.Load(); got != tt.wantAttempts {
				t.Errorf("child provider attempts = %d, want %d", got, tt.wantAttempts)
			}
			updates := peer.snapshot()
			if got := acpE2EAgentText(updates); !strings.Contains(got, acpE2EDelegateLeadText) || !strings.Contains(got, acpE2EDelegateFinalText) {
				t.Errorf("agent text = %q, want lead %q and final %q", got, acpE2EDelegateLeadText, acpE2EDelegateFinalText)
			}
			assertACPE2EDelegateFailureUpdates(t, updates, created.SessionID, tt.wantFailure)

			proc.finish(t)
			if peer.lineCount() == 0 {
				t.Error("steiner acp wrote no stdout frames")
			}
			for _, err := range peer.problems() {
				t.Error(err)
			}
		})
	}
}

// acpE2EDelegateSettled reports whether the child failure and failed parent
// tool call are both recorded.
func acpE2EDelegateSettled(updates []acpE2EUpdate, parentID, wantFailure string) bool {
	childID := parentID + ":child-1"
	idle := false
	failed := false
	for _, u := range updates {
		switch {
		case u.Kind == "subagent_update" && u.UpdateSessionID == childID && u.State == "idle" && u.StopReason == "error":
			idle = true
		case u.Kind == "tool_call_update" && u.ToolCallID == acpE2EDelegateCallID && u.Status == "failed":
			failed = strings.Contains(u.ToolText, wantFailure)
		}
	}
	return idle && failed
}

func assertACPE2EDelegateFailureUpdates(t *testing.T, updates []acpE2EUpdate, parentID, wantFailure string) {
	t.Helper()
	childID := parentID + ":child-1"
	runningIdx, idleIdx, failedIdx := -1, -1, -1
	for i, u := range updates {
		switch {
		case u.Kind == "subagent_update" && u.UpdateSessionID == childID:
			if u.SessionID != parentID {
				t.Errorf("subagent_update sessionId = %q, want parent %q", u.SessionID, parentID)
			}
			switch {
			case u.State == "running" && runningIdx < 0:
				runningIdx = i
			case u.State == "idle" && u.StopReason == "error" && idleIdx < 0:
				idleIdx = i
			}
		case u.Kind == "tool_call_update" && u.ToolCallID == acpE2EDelegateCallID && u.Status == "failed" && failedIdx < 0:
			if u.SessionID != parentID {
				t.Errorf("delegation tool_call_update sessionId = %q, want parent %q", u.SessionID, parentID)
			}
			if !strings.Contains(u.ToolText, wantFailure) {
				t.Errorf("delegation tool_call_update text = %q, want substring %q", u.ToolText, wantFailure)
			}
			failedIdx = i
		}
	}
	if runningIdx < 0 {
		t.Errorf("no subagent_update announced child %q running", childID)
	}
	if idleIdx < 0 {
		t.Errorf("no subagent_update settled child %q idle with stopReason error", childID)
	}
	if failedIdx < 0 {
		t.Errorf("no failed tool_call_update for delegation call %q", acpE2EDelegateCallID)
	}
	if runningIdx >= 0 && idleIdx >= 0 && idleIdx <= runningIdx {
		t.Errorf("child idle update index %d precedes running update index %d", idleIdx, runningIdx)
	}
	if runningIdx >= 0 && failedIdx >= 0 && failedIdx <= runningIdx {
		t.Errorf("parent failed tool call index %d precedes child running index %d", failedIdx, runningIdx)
	}
	if idleIdx >= 0 && failedIdx >= 0 && failedIdx < idleIdx {
		t.Errorf("parent failed tool call index %d precedes child idle index %d", failedIdx, idleIdx)
	}
}

// newACPE2EDelegationProvider starts a scripted OpenAI-compatible server for a
// parent that delegates once to a failing sanity_check child. It returns the
// server and the child request counter.
func newACPE2EDelegationProvider(t *testing.T, mode acpE2EFailureMode) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var childAttempts atomic.Int64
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
		hasToolResult := func(id string) bool {
			for _, m := range req.Messages {
				if m.Role == "tool" && m.ToolCallID == id {
					return true
				}
			}
			return false
		}
		var reply acpE2EReply
		switch {
		case hasToolResult(acpE2EDelegateCallID):
			reply = acpE2EReply{content: acpE2EDelegateFinalText}
		case bytes.Contains(body, []byte(acpE2EDelegateChildMarker)):
			childAttempts.Add(1)
			writeACPE2EChildFailure(t, w, req.Stream, mode)
			return
		case bytes.Contains(body, []byte(acpE2EDelegatePromptMarker)):
			args, err := json.Marshal(map[string]any{
				"type":             "sanity_check",
				"objective":        acpE2EDelegateChildMarker,
				"context":          "scripted parent delegation context",
				"deliverable":      "scripted child result",
				"constraints":      []string{},
				"success_criteria": []string{},
				"checks":           []string{},
			})
			if err != nil {
				t.Errorf("marshal sub_agent arguments: %v", err)
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			reply = acpE2EReply{
				content:   acpE2EDelegateLeadText,
				toolName:  "sub_agent",
				toolID:    acpE2EDelegateCallID,
				arguments: string(args),
			}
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
	return srv, &childAttempts
}

func writeACPE2EChildFailure(t *testing.T, w http.ResponseWriter, stream bool, mode acpE2EFailureMode) {
	switch mode {
	case acpE2EFailureQuota:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		if _, err := w.Write([]byte(`{"error":{"code":"insufficient_quota","message":"scripted quota exhaustion"}}`)); err != nil {
			t.Errorf("write quota failure: %v", err)
		}
	case acpE2EFailureTruncated:
		if !stream {
			t.Errorf("child retry-exhaustion request was not streaming")
			http.Error(w, "stream required", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		// Role-only chunk with no finish_reason or [DONE] truncates the stream
		// without delivering visible output to reset on retry.
		if err := writeACPE2EEvent(w, map[string]any{"role": "assistant"}, ""); err != nil {
			t.Errorf("write truncated stream: %v", err)
		}
	default:
		t.Error("unknown scripted child failure mode")
		http.Error(w, "unknown failure mode", http.StatusInternalServerError)
	}
}

// acpE2EProcess is a running steiner acp binary and its client-side peer.
type acpE2EProcess struct {
	peer    *acpE2EPeer
	stdin   io.WriteCloser
	ctx     context.Context
	exited  chan struct{}
	waitErr error
	stderr  *bytes.Buffer
}

func startACPE2EProcess(t *testing.T, bin, project, home string) *acpE2EProcess {
	t.Helper()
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

	p := &acpE2EProcess{
		peer:   newACPE2EPeer(stdin),
		stdin:  stdin,
		ctx:    ctx,
		exited: make(chan struct{}),
		stderr: &stderr,
	}
	go func() {
		p.waitErr = cmd.Wait()
		close(p.exited)
	}()
	go func() {
		p.peer.readLoop(stdout)
		_ = stdout.Close()
	}()
	t.Cleanup(func() {
		cancel()
		<-p.exited
		if t.Failed() {
			t.Logf("steiner acp stderr:\n%s", p.stderr.String())
		}
	})
	return p
}

// finish closes stdin, waits for the process and stdout, and checks a clean exit.
func (p *acpE2EProcess) finish(t *testing.T) {
	t.Helper()
	if err := p.stdin.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	select {
	case <-p.exited:
	case <-time.After(acpE2EExitTimeout):
		t.Fatalf("steiner acp did not exit within %s of stdin closing", acpE2EExitTimeout)
	}
	if p.waitErr != nil {
		t.Errorf("steiner acp exit: %v, want exit code 0", p.waitErr)
	}
	select {
	case <-p.peer.done:
	case <-time.After(acpE2EExitTimeout):
		t.Fatal("stdout did not reach EOF after steiner acp exited")
	}
}
