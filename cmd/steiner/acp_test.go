package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/acp"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

func preserveACPSlogDefault(t *testing.T) {
	t.Helper()
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
}

func TestACPCommandRegistered(t *testing.T) {
	root := newRootCommand()
	cmd, _, err := root.Find([]string{"acp"})
	if err != nil {
		t.Fatalf("Find(acp) error = %v", err)
	}
	if cmd == root || cmd.Name() != "acp" {
		t.Fatalf("Find(acp) = %v, want the acp subcommand", cmd)
	}
}

func TestACPCommandEOFExitsCleanly(t *testing.T) {
	preserveACPSlogDefault(t)
	setUserHome(t, t.TempDir())

	root := newRootCommand()
	var stdout, stderr bytes.Buffer
	root.SetIn(strings.NewReader(""))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"acp"})

	if err := root.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestACPCommandPanicReturnsErrorWithoutStdout(t *testing.T) {
	preserveACPSlogDefault(t)
	setUserHome(t, t.TempDir())
	previous := acpServeRunner
	t.Cleanup(func() { acpServeRunner = previous })
	acpServeRunner = func(context.Context, *acp.Server, io.Reader, io.Writer) error {
		panic("serve boom")
	}

	root := newRootCommand()
	var stdout, stderr bytes.Buffer
	root.SetIn(strings.NewReader(""))
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs([]string{"acp"})

	if err := root.Execute(); err == nil || err.Error() != "acp: panic: serve boom" {
		t.Fatalf("Execute() error = %v, want acp: panic: serve boom", err)
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if !strings.Contains(stderr.String(), "serve boom") || !strings.Contains(stderr.String(), "goroutine ") {
		t.Errorf("stderr = %q, want the panic value and a stack trace", stderr.String())
	}
}

func TestLockedWriterSerialisesConcurrentWrites(t *testing.T) {
	// bytes.Buffer is not safe for concurrent use, so a shared notice buffer
	// across session builds relies on lockedWriter serialising every write.
	var destination bytes.Buffer
	w := &lockedWriter{w: &destination}
	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.Write([]byte("notice\n")); err != nil {
				t.Errorf("Write() error = %v", err)
			}
		}()
	}
	wg.Wait()
	if got := strings.Count(destination.String(), "notice\n"); got != 16 {
		t.Errorf("notice count = %d, want 16", got)
	}
}

func TestConfigureACPLoggerDestination(t *testing.T) {
	t.Run("stderr by default", func(t *testing.T) {
		preserveACPSlogDefault(t)
		var stderr bytes.Buffer
		logger, closer, err := configureACPLogger(&stderr, &cliFlags{verbose: true})
		if err != nil {
			t.Fatalf("configureACPLogger() error = %v", err)
		}
		if closer != nil {
			t.Fatal("closer = non-nil, want none")
		}
		logger.Debug("acp diagnostic")
		if !strings.Contains(stderr.String(), "acp diagnostic") {
			t.Errorf("stderr = %q, want the diagnostic", stderr.String())
		}
	})

	t.Run("configured log file", func(t *testing.T) {
		preserveACPSlogDefault(t)
		logFile := filepath.Join(t.TempDir(), "session.log")
		var stderr bytes.Buffer
		logger, closer, err := configureACPLogger(&stderr, &cliFlags{logFile: logFile})
		if err != nil {
			t.Fatalf("configureACPLogger() error = %v", err)
		}
		if closer == nil {
			t.Fatal("closer = nil, want log file closer")
		}
		logger.Info("acp file diagnostic")
		if err := closer(); err != nil {
			t.Fatalf("close logger file: %v", err)
		}
		if stderr.Len() != 0 {
			t.Errorf("stderr = %q, want empty", stderr.String())
		}
		data, err := os.ReadFile(output.SlogPath(logFile))
		if err != nil {
			t.Fatalf("read slog file: %v", err)
		}
		if !strings.Contains(string(data), "acp file diagnostic") {
			t.Errorf("slog file = %q, want the diagnostic", string(data))
		}
	})
}

func TestACPCommandInitializeOverStdio(t *testing.T) {
	preserveACPSlogDefault(t)
	setUserHome(t, t.TempDir())

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	t.Cleanup(func() {
		_ = inW.Close()
		_ = inR.Close()
		_ = outR.Close()
		_ = outW.Close()
	})

	root := newRootCommand()
	var stderr bytes.Buffer
	root.SetIn(inR)
	root.SetOut(outW)
	root.SetErr(&stderr)
	root.SetArgs([]string{"acp"})

	done := make(chan error, 1)
	go func() { done <- root.Execute() }()

	request := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1,"clientInfo":{"name":"test-client","version":"1.0.0"},"clientCapabilities":{}}}` + "\n"
	if _, err := io.WriteString(inW, request); err != nil {
		t.Fatalf("write initialize request: %v", err)
	}

	reader := bufio.NewReader(outR)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatalf("read initialize response: %v", err)
	}
	if err := inW.Close(); err != nil {
		t.Fatalf("close stdin: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Execute() error = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Execute() did not return after stdin EOF")
	}

	var resp struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Error   json.RawMessage `json:"error"`
		Result  *struct {
			ProtocolVersion int `json:"protocolVersion"`
			AgentInfo       struct {
				Name    string `json:"name"`
				Version string `json:"version"`
			} `json:"agentInfo"`
			AuthMethods []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"authMethods"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(line), &resp); err != nil {
		t.Fatalf("stdout line %q is not a JSON-RPC response: %v", line, err)
	}
	if resp.JSONRPC != "2.0" {
		t.Errorf("jsonrpc = %q, want 2.0", resp.JSONRPC)
	}
	if string(resp.ID) != "1" {
		t.Errorf("id = %s, want 1", resp.ID)
	}
	if len(resp.Error) != 0 && string(resp.Error) != "null" {
		t.Fatalf("error = %s, want none", resp.Error)
	}
	if resp.Result == nil {
		t.Fatalf("result = nil in response %q", line)
	}
	if resp.Result.ProtocolVersion != 1 {
		t.Errorf("protocolVersion = %d, want 1", resp.Result.ProtocolVersion)
	}
	if resp.Result.AgentInfo.Name != "steiner" {
		t.Errorf("agentInfo.name = %q, want steiner", resp.Result.AgentInfo.Name)
	}
	if resp.Result.AgentInfo.Version != version {
		t.Errorf("agentInfo.version = %q, want %q", resp.Result.AgentInfo.Version, version)
	}
	if len(resp.Result.AuthMethods) != 1 || resp.Result.AuthMethods[0].ID != "codex-chatgpt" {
		t.Errorf("authMethods = %+v, want the codex-chatgpt method", resp.Result.AuthMethods)
	}
	rest, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read trailing stdout: %v", err)
	}
	if len(rest) != 0 {
		t.Errorf("unexpected trailing stdout: %q", rest)
	}
}

func TestACPCodexLoginWritesToStderr(t *testing.T) {
	previous := acpCodexLoginRunner
	t.Cleanup(func() { acpCodexLoginRunner = previous })
	type loginCall struct {
		ctx  context.Context
		out  io.Writer
		opts codexLoginOptions
	}
	var calls []loginCall
	acpCodexLoginRunner = func(ctx context.Context, out io.Writer, opts codexLoginOptions) error {
		calls = append(calls, loginCall{ctx: ctx, out: out, opts: opts})
		_, err := io.WriteString(out, "Opening browser to authenticate with OpenAI...\n")
		return err
	}

	var stderr bytes.Buffer
	login := acpCodexLogin(&stderr)
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, "marker")
	if err := login(ctx); err != nil {
		t.Fatalf("login() error = %v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("login runner calls = %d, want 1", len(calls))
	}
	if calls[0].ctx != ctx {
		t.Error("login runner context = authenticate request context, want the caller context")
	}
	if calls[0].opts != (codexLoginOptions{}) {
		t.Errorf("login runner options = %+v, want zero-value options", calls[0].opts)
	}
	if calls[0].out == nil {
		t.Fatal("login runner output writer = nil, want the stderr writer")
	}
	if !strings.Contains(stderr.String(), "Opening browser") {
		t.Errorf("stderr = %q, want the browser-flow status line", stderr.String())
	}
}

func TestACPTrustProcessWide(t *testing.T) {
	tests := []struct {
		name string
		flag bool
		env  string
		want bool
	}{
		{name: "untrusted", want: false},
		{name: "flag", flag: true, want: true},
		{name: "env 1", env: "1", want: true},
		{name: "env true uppercase", env: "TRUE", want: true},
		{name: "env 0", env: "0", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(trustProjectConfigEnv, tt.env)
			if got := acpTrustProcessWide(&cliFlags{trustProjectConfig: tt.flag}); got != tt.want {
				t.Errorf("acpTrustProcessWide() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestACPConfigLoaderUsesExplicitPath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "explicit.yaml")
	writeFile(t, path, "limits:\n  max_turns: 29\n")
	setUserHome(t, t.TempDir())
	load := acpConfigLoader(&cobra.Command{}, &cliFlags{configPath: path})
	cfg, err := load(root, config.ProjectTrustTrusted)
	if err != nil {
		t.Fatalf("explicit config load error = %v", err)
	}
	if cfg.Limits.MaxTurns != 29 {
		t.Errorf("limits.max_turns = %d, want 29 from explicit config", cfg.Limits.MaxTurns)
	}
}

func TestACPConfigLoaderAnchorsProjectRoot(t *testing.T) {
	root := t.TempDir()
	mustMkdirAll(t, filepath.Join(root, ".steiner"))
	writeFile(t, filepath.Join(root, ".steiner", "config.yaml"), "limits:\n  max_turns: 17\n")
	setUserHome(t, t.TempDir())

	load := acpConfigLoader(&cobra.Command{}, &cliFlags{})
	cfg, err := load(root, config.ProjectTrustTrusted)
	if err != nil {
		t.Fatalf("trusted load error = %v", err)
	}
	if cfg.Limits.MaxTurns != 17 {
		t.Errorf("limits.max_turns = %d, want 17 from the project config", cfg.Limits.MaxTurns)
	}
	if _, err := load(root, config.ProjectTrustUntrusted); !errors.Is(err, config.ErrProjectUntrusted) {
		t.Errorf("untrusted load error = %v, want %v", err, config.ErrProjectUntrusted)
	}
}

func TestACPSessionFactoryRuntimeOptions(t *testing.T) {
	sink := evt.NoopSink{}
	spec := acp.SessionSpec{
		ProjectRoot:     "/project",
		ExtraRoots:      []string{"/extra"},
		MCPServers:      map[string]config.MCPServerConfig{"srv": {Enabled: true}},
		ConfigTrust:     config.ProjectTrustTrusted,
		ToolEnvOptions:  []func(*builtin.Env){func(*builtin.Env) {}},
		Events:          sink,
		ThreadID:        "thread-1",
		ResumeSessionID: "session-1",
	}
	notice := &bytes.Buffer{}
	opts := acpRuntimeOptionsForSession(spec, notice)

	if opts.ProjectRoot != spec.ProjectRoot || opts.WorkDir != spec.ProjectRoot {
		t.Errorf("roots = %q/%q, want %q", opts.ProjectRoot, opts.WorkDir, spec.ProjectRoot)
	}
	if len(opts.ExtraRoots) != 1 || opts.ExtraRoots[0] != "/extra" {
		t.Errorf("ExtraRoots = %v, want [/extra]", opts.ExtraRoots)
	}
	if !opts.ExtraMCPServers["srv"].Enabled {
		t.Errorf("ExtraMCPServers = %+v, want srv forwarded", opts.ExtraMCPServers)
	}
	if opts.MCPNoticeWriter != io.Writer(notice) {
		t.Errorf("MCPNoticeWriter = %v, want the injected writer", opts.MCPNoticeWriter)
	}
	if opts.ConfigTrust == nil || *opts.ConfigTrust != spec.ConfigTrust {
		t.Errorf("ConfigTrust = %v, want pointer to %v", opts.ConfigTrust, spec.ConfigTrust)
	}
	if len(opts.ToolEnvOptions) != 1 {
		t.Errorf("ToolEnvOptions len = %d, want 1", len(opts.ToolEnvOptions))
	}
	if opts.Events != evt.EventSink(sink) {
		t.Errorf("Events = %v, want the session sink", opts.Events)
	}
	if opts.HandleRunSignals || opts.ConfigureGlobalLogger || opts.NoteGlobalResume {
		t.Errorf("process hooks = %v/%v/%v, want all false", opts.HandleRunSignals, opts.ConfigureGlobalLogger, opts.NoteGlobalResume)
	}
	if opts.ThreadID != "thread-1" || opts.ResumeSessionID != "session-1" {
		t.Errorf("ThreadID/ResumeSessionID = %q/%q, want thread-1/session-1", opts.ThreadID, opts.ResumeSessionID)
	}
}
