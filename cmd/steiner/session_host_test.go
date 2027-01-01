package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
)

type sessionHostEventSink struct {
	mu     sync.Mutex
	events []evt.Event
}

func (s *sessionHostEventSink) Emit(event evt.Event) {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
}

func (s *sessionHostEventSink) snapshot() []evt.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]evt.Event(nil), s.events...)
}

func prepareSessionHostEnvironment(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	setUserHome(t, home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(home, ".local", "state"))
	useSeededModelsDevCache(t)
	stubRuntimeOptionsWarmup(t)
	return home
}

func writeSessionHostConfig(t *testing.T, home, baseURL string) {
	t.Helper()
	dir := filepath.Join(home, ".config", "steiner")
	mustMkdirAll(t, dir)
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
      advanced:
        limits:
          max_output_tokens: 256
          context_window: 128000
limits:
  max_turns: 4
`, baseURL))
}

// newScriptedSessionHostProvider starts an OpenAI-compatible httptest server
// that waits for waitFor simultaneous requests before replying. Each response
// echoes the last marker found in the request body.
func newScriptedSessionHostProvider(t *testing.T, waitFor int, markers ...string) *httptest.Server {
	t.Helper()
	if waitFor < 1 {
		waitFor = 1
	}
	var (
		mu      sync.Mutex
		arrived int
		ready   = make(chan struct{})
	)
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
		mu.Lock()
		arrived++
		if arrived == waitFor {
			close(ready)
		}
		mu.Unlock()
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			http.Error(w, "scripted provider timed out waiting for concurrent requests", http.StatusBadRequest)
			return
		}
		marker := lastSessionHostMarker(body, markers)
		if marker == "" {
			http.Error(w, "scripted provider: request carried no marker", http.StatusBadRequest)
			return
		}
		reply := "scripted reply to " + marker
		if bytes.Contains(body, []byte(`"stream":true`)) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":%q}}]}\n\n", reply)
			_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func lastSessionHostMarker(body []byte, markers []string) string {
	var best string
	bestAt := -1
	for _, marker := range markers {
		if at := bytes.LastIndex(body, []byte(marker)); at > bestAt {
			best = marker
			bestAt = at
		}
	}
	return best
}

func captureSessionHostStdout(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "session-host-stdout")
	if err != nil {
		t.Fatalf("CreateTemp(stdout capture): %v", err)
	}
	original := os.Stdout
	os.Stdout = f
	t.Cleanup(func() {
		os.Stdout = original
		_ = f.Close()
	})
	return f
}

func assertSessionHostStdoutEmpty(t *testing.T, f *os.File) {
	t.Helper()
	if err := f.Sync(); err != nil {
		t.Fatalf("sync stdout capture: %v", err)
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatalf("stat stdout capture: %v", err)
	}
	if info.Size() == 0 {
		return
	}
	data, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatalf("read stdout capture: %v", err)
	}
	t.Fatalf("os.Stdout captured %d bytes: %q", len(data), data)
}

func promptSessionHostContext(ctx context.Context, host *sessionHost, text string) error {
	sess := host.Session()
	if sess == nil {
		return errors.New("host session is nil")
	}
	if err := sess.Handle(ctx, interactive.SubmitPrompt{Text: text}); err != nil {
		return fmt.Errorf("Handle(SubmitPrompt %q): %w", text, err)
	}
	if !sess.WaitRuns(ctx) {
		return fmt.Errorf("WaitRuns after %q timed out", text)
	}
	return nil
}

func promptSessionHost(t *testing.T, host *sessionHost, text string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := promptSessionHostContext(ctx, host, text); err != nil {
		t.Fatalf("prompt %q: %v", text, err)
	}
}

func sessionHostConversationHas(sess *interactive.Session, role agent.MessageRole, sub string) bool {
	for _, message := range sess.Conversation() {
		if message.Role == role && strings.Contains(message.Content, sub) {
			return true
		}
	}
	return false
}

func assertSessionHostConversationIsolated(t *testing.T, sess *interactive.Session, ownMarker string, foreignMarkers ...string) {
	t.Helper()
	if sess == nil {
		t.Fatal("session is nil")
	}
	for _, message := range sess.Conversation() {
		for _, foreign := range foreignMarkers {
			if strings.Contains(message.Content, foreign) {
				t.Errorf("conversation %s message contains foreign marker %q: %q", message.Role, foreign, message.Content)
			}
		}
	}
	if !sessionHostConversationHas(sess, agent.MessageRoleUser, ownMarker) {
		t.Errorf("conversation missing user message containing %q: %+v", ownMarker, sess.Conversation())
	}
	if !sessionHostConversationHas(sess, agent.MessageRoleAssistant, "scripted reply to "+ownMarker) {
		t.Errorf("conversation missing assistant reply for %q: %+v", ownMarker, sess.Conversation())
	}
}

func assertSessionHostEventsIsolated(t *testing.T, sink *sessionHostEventSink, ownMarker string, foreignMarkers ...string) {
	t.Helper()
	events := sink.snapshot()
	sawOwn := false
	for _, event := range events {
		data, err := json.Marshal(event)
		if err != nil {
			t.Fatalf("marshal event %s: %v", event.Type, err)
		}
		text := string(data)
		if event.Type == evt.EventTypeHistoryLoaded {
			// Prompt history is shared by every session under one home, so this
			// event lists prompts from all hosts; it is not host transcript state.
			continue
		}
		for _, foreign := range foreignMarkers {
			if strings.Contains(text, foreign) {
				t.Errorf("event stream contains foreign marker %q: %s", foreign, text)
			}
		}
		if strings.Contains(text, ownMarker) {
			sawOwn = true
		}
	}
	if !sawOwn {
		t.Errorf("event stream missing own marker %q (%d events)", ownMarker, len(events))
	}
}

func TestSessionHostRunsTwoHostsConcurrentlyWithoutStdout(t *testing.T) {
	home := prepareSessionHostEnvironment(t)
	srv := newScriptedSessionHostProvider(t, 2, "host-a-marker", "host-b-marker")
	writeSessionHostConfig(t, home, srv.URL)
	stdout := captureSessionHostStdout(t)

	rootA := t.TempDir()
	rootB := t.TempDir()
	sinkA := &sessionHostEventSink{}
	sinkB := &sessionHostEventSink{}
	trust := config.ProjectTrustIgnore

	hostA, err := buildSessionHost(context.Background(), &cliFlags{exec: true}, runtimeOptions{
		ProjectRoot: rootA,
		WorkDir:     rootA,
		ConfigTrust: &trust,
		Events:      sinkA,
		ThreadID:    "thread-a",
	})
	if err != nil {
		t.Fatalf("buildSessionHost(host A) error = %v", err)
	}
	t.Cleanup(func() { _ = hostA.Close(context.Background()) })

	hostB, err := buildSessionHost(context.Background(), &cliFlags{exec: true}, runtimeOptions{
		ProjectRoot: rootB,
		WorkDir:     rootB,
		ConfigTrust: &trust,
		Events:      sinkB,
		ThreadID:    "thread-b",
	})
	if err != nil {
		t.Fatalf("buildSessionHost(host B) error = %v", err)
	}
	t.Cleanup(func() { _ = hostB.Close(context.Background()) })

	if got := hostA.Session().ThreadID(); got != "thread-a" {
		t.Errorf("host A ThreadID = %q, want thread-a", got)
	}
	if got := hostB.Session().ThreadID(); got != "thread-b" {
		t.Errorf("host B ThreadID = %q, want thread-b", got)
	}
	if hostA.Session().SessionID() == hostB.Session().SessionID() {
		t.Fatal("two hosts share one session ID")
	}
	choices := hostA.ModelChoices()
	if len(choices) == 0 {
		t.Fatal("host A ModelChoices() returned no choices")
	}
	currentChoice := false
	for _, choice := range choices {
		if choice.Ref == "test" && choice.Current {
			currentChoice = true
		}
	}
	if !currentChoice {
		t.Fatalf("host A ModelChoices() = %#v, want the current test choice", choices)
	}
	rm, err := hostA.ResolveModel("test")
	if err != nil {
		t.Fatalf("host A ResolveModel(test) error = %v", err)
	}
	if got := rm.BackendModelID; got != "test-model" {
		t.Errorf("host A ResolveModel(test) backend = %q, want test-model", got)
	}

	var wg sync.WaitGroup
	promptErrs := make(chan error, 2)
	for _, job := range []struct {
		host   *sessionHost
		marker string
	}{
		{host: hostA, marker: "host-a-marker"},
		{host: hostB, marker: "host-b-marker"},
	} {
		wg.Add(1)
		go func(host *sessionHost, marker string) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if err := promptSessionHostContext(ctx, host, marker); err != nil {
				promptErrs <- err
			}
		}(job.host, job.marker)
	}
	wg.Wait()
	close(promptErrs)
	for err := range promptErrs {
		t.Errorf("concurrent prompt failed: %v", err)
	}

	assertSessionHostConversationIsolated(t, hostA.Session(), "host-a-marker", "host-b-marker")
	assertSessionHostConversationIsolated(t, hostB.Session(), "host-b-marker", "host-a-marker")
	assertSessionHostEventsIsolated(t, sinkA, "host-a-marker", "host-b-marker")
	assertSessionHostEventsIsolated(t, sinkB, "host-b-marker", "host-a-marker")

	sandboxTmpDirs := []string{}
	for _, host := range []*sessionHost{hostA, hostB} {
		if host.rt != nil && host.rt.sandbox != nil && host.rt.sandbox.TmpDir() != "" {
			sandboxTmpDirs = append(sandboxTmpDirs, host.rt.sandbox.TmpDir())
		}
	}

	var closeWG sync.WaitGroup
	closeErrs := make(chan error, 4)
	for _, host := range []*sessionHost{hostA, hostB} {
		for range 2 {
			closeWG.Add(1)
			go func(host *sessionHost) {
				defer closeWG.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if err := host.Close(ctx); err != nil {
					closeErrs <- err
				}
			}(host)
		}
	}
	closeWG.Wait()
	close(closeErrs)
	for err := range closeErrs {
		t.Errorf("Close() error = %v", err)
	}

	for _, dir := range sandboxTmpDirs {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("sandbox tmp dir %q still present after Close: %v", dir, err)
		}
	}
	store, err := session.NewStore(filepath.Join(home, ".config", "steiner", "sessions"))
	if err != nil {
		t.Fatalf("session.NewStore() error = %v", err)
	}
	for _, host := range []*sessionHost{hostA, hostB} {
		if _, err := store.Load(host.Session().SessionID()); err != nil {
			t.Errorf("store.Load(%q) after Close error = %v", host.Session().SessionID(), err)
		}
	}
	assertSessionHostStdoutEmpty(t, stdout)
}

func TestSessionHostResumeRestoresConversationAndThread(t *testing.T) {
	home := prepareSessionHostEnvironment(t)
	srv := newScriptedSessionHostProvider(t, 1, "resume-marker-one", "resume-marker-two")
	writeSessionHostConfig(t, home, srv.URL)
	stdout := captureSessionHostStdout(t)

	root := t.TempDir()
	trust := config.ProjectTrustIgnore
	host, err := buildSessionHost(context.Background(), &cliFlags{exec: true}, runtimeOptions{
		ProjectRoot: root,
		WorkDir:     root,
		ConfigTrust: &trust,
		Events:      &sessionHostEventSink{},
		ThreadID:    "thread-resume",
	})
	if err != nil {
		t.Fatalf("buildSessionHost() error = %v", err)
	}
	t.Cleanup(func() { _ = host.Close(context.Background()) })
	promptSessionHost(t, host, "resume-marker-one")
	sessionID := host.Session().SessionID()
	if sessionID == "" {
		t.Fatal("host session ID is empty")
	}
	if err := host.Close(context.Background()); err != nil {
		t.Fatalf("host Close() error = %v", err)
	}

	resumed, err := buildSessionHost(context.Background(), &cliFlags{exec: true}, runtimeOptions{
		ProjectRoot:     root,
		WorkDir:         root,
		ConfigTrust:     &trust,
		Events:          &sessionHostEventSink{},
		ThreadID:        "thread-ignored",
		ResumeSessionID: sessionID,
	})
	if err != nil {
		t.Fatalf("buildSessionHost(resume) error = %v", err)
	}
	t.Cleanup(func() { _ = resumed.Close(context.Background()) })

	if got := resumed.Session().SessionID(); got != sessionID {
		t.Errorf("resumed SessionID = %q, want %q", got, sessionID)
	}
	if got := resumed.Session().ThreadID(); got != "thread-resume" {
		t.Errorf("resumed ThreadID = %q, want thread-resume", got)
	}
	assertSessionHostConversationIsolated(t, resumed.Session(), "resume-marker-one")

	promptSessionHost(t, resumed, "resume-marker-two")
	assertSessionHostConversationIsolated(t, resumed.Session(), "resume-marker-one")
	assertSessionHostConversationIsolated(t, resumed.Session(), "resume-marker-two")
	if err := resumed.Close(context.Background()); err != nil {
		t.Fatalf("resumed Close() error = %v", err)
	}
	assertSessionHostStdoutEmpty(t, stdout)
}

func TestSessionHostRestoreFailureClosesHost(t *testing.T) {
	home := prepareSessionHostEnvironment(t)
	srv := newScriptedSessionHostProvider(t, 1, "unused-marker")
	writeSessionHostConfig(t, home, srv.URL)
	stdout := captureSessionHostStdout(t)

	root := t.TempDir()
	trust := config.ProjectTrustIgnore
	_, err := buildSessionHost(context.Background(), &cliFlags{exec: true}, runtimeOptions{
		ProjectRoot:     root,
		WorkDir:         root,
		ConfigTrust:     &trust,
		Events:          &sessionHostEventSink{},
		ResumeSessionID: "missing-session-id",
	})
	if err == nil {
		t.Fatal("buildSessionHost(missing resume) error = nil, want restore failure")
	}

	entries, readErr := os.ReadDir(filepath.Join(root, ".steiner", "tmp", "sandbox-tmp"))
	if readErr == nil && len(entries) != 0 {
		t.Errorf("sandbox tmp parent still has %d entries after restore failure cleanup", len(entries))
	}
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Errorf("read sandbox tmp parent after restore failure: %v", readErr)
	}
	assertSessionHostStdoutEmpty(t, stdout)
}

// TestSessionHostCloseWritesShutdownCompleteToSlogFile proves a host owning a
// real log file keeps steiner.slog open through its quit summary and then
// closes the handle.
func TestSessionHostCloseWritesShutdownCompleteToSlogFile(t *testing.T) {
	home := prepareSessionHostEnvironment(t)
	srv := newScriptedSessionHostProvider(t, 1, "unused-marker")
	writeSessionHostConfig(t, home, srv.URL)
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })

	root := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "session.log")
	trust := config.ProjectTrustIgnore
	host, err := buildSessionHost(context.Background(), &cliFlags{exec: true, logFile: logFile}, runtimeOptions{
		ProjectRoot:           root,
		WorkDir:               root,
		ConfigTrust:           &trust,
		Events:                &sessionHostEventSink{},
		ConfigureGlobalLogger: true,
	})
	if err != nil {
		t.Fatalf("buildSessionHost() error = %v", err)
	}
	if host.rt.closeLog == nil {
		t.Fatal("host runtime has no slog closer despite ConfigureGlobalLogger")
	}
	if err := host.Close(context.Background()); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := host.Close(context.Background()); err != nil {
		t.Fatalf("second Close() error = %v", err)
	}

	data, err := os.ReadFile(output.SlogPath(logFile))
	if err != nil {
		t.Fatalf("read slog file: %v", err)
	}
	text := string(data)
	for _, parts := range [][]string{
		{`msg="shutdown step done"`, "step=closeRuntime"},
		{`msg="shutdown complete"`},
	} {
		if !slogFileHasLine(text, parts...) {
			t.Errorf("slog file missing line with %v\nlog:\n%s", parts, text)
		}
	}
	// A second closeRuntimeLog on a copy of the runtime must not touch the
	// handle, and the writer must already be closed.
	closeRuntimeLog(host.rt)
	assertSlogWriterClosed(t, logFile)
}
