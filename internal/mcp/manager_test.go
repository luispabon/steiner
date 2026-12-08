package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/mcp/testdata/fixtureserver"
	"github.com/luispabon/steiner/internal/tool"
)

// TestManagerConnect drives the Manager against the step-1 fixture server
// unsandboxed (wrap == nil) so the tests run on every platform.
func TestManagerConnect(t *testing.T) {
	fixtureBin := buildFixture(t)

	server := func(env map[string]string) config.MCPServerConfig {
		return config.MCPServerConfig{Enabled: true, Command: fixtureBin, Env: fixtureEnv(env)}
	}

	t.Run("disabled config starts nothing", func(t *testing.T) {
		touch := filepath.Join(t.TempDir(), "touch.txt")
		cfg := config.MCPConfig{
			Enabled: false,
			Servers: map[string]config.MCPServerConfig{
				"fixture": server(map[string]string{"STEINER_FIXTURE_TOUCH": touch}),
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		if got := m.ToolDefs(); len(got) != 0 {
			t.Fatalf("ToolDefs() has %d tools, want 0", len(got))
		}
		if _, err := os.Stat(touch); !os.IsNotExist(err) {
			t.Fatalf("touch file exists (%v), want none: server was started", err)
		}
	})

	t.Run("disabled server is skipped", func(t *testing.T) {
		touch := filepath.Join(t.TempDir(), "touch.txt")
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"fixture": {
					Enabled: false,
					Command: fixtureBin,
					Env:     fixtureEnv(map[string]string{"STEINER_FIXTURE_TOUCH": touch}),
				},
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		if got := m.ToolDefs(); len(got) != 0 {
			t.Fatalf("ToolDefs() has %d tools, want 0", len(got))
		}
		if _, err := os.Stat(touch); !os.IsNotExist(err) {
			t.Fatalf("touch file exists (%v), want none: disabled server was started", err)
		}
	})

	t.Run("failed server is reported and does not abort others", func(t *testing.T) {
		var warns, infos []string
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"bad":  {Enabled: true, Command: "/nonexistent/steiner-no-such-binary"},
				"good": server(nil),
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{
			WarnFn: func(msg string) { warns = append(warns, msg) },
			InfoFn: func(msg string) { infos = append(infos, msg) },
			Stderr: io.Discard,
		})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		defs := m.ToolDefs()
		if len(defs) != 6 {
			t.Fatalf("ToolDefs() has %d tools, want 6 (echo, boom, readonly_echo, die, sleep, big_output)", len(defs))
		}
		// onWarn carries failures only; a successful connect goes to onInfo so
		// a healthy startup emits no warnings.
		if len(warns) != 1 {
			t.Fatalf("got %d warnings, want 1 (the failure only): %v", len(warns), warns)
		}
		if !strings.Contains(warns[0], "bad") || !strings.Contains(warns[0], "failed to connect") {
			t.Errorf("warning %q does not report server %q failure", warns[0], "bad")
		}
		if len(infos) != 1 {
			t.Fatalf("got %d info messages, want 1 (the successful connect): %v", len(infos), infos)
		}
		if !strings.Contains(infos[0], `"good"`) || !strings.Contains(infos[0], "connected") {
			t.Errorf("info %q does not report server %q connect", infos[0], "good")
		}
		for _, d := range defs {
			if d.MCP.Server != "good" {
				t.Errorf("tool %q MCP.Server = %q, want %q", d.Name, d.MCP.Server, "good")
			}
		}
	})

	t.Run("nil reporting callbacks are tolerated", func(t *testing.T) {
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"bad":  {Enabled: true, Command: "/nonexistent/steiner-no-such-binary"},
				"good": server(nil),
			},
		}

		// A failing server with no reporting callbacks must not panic; the
		// healthy server's tools still arrive.
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		if got := len(m.ToolDefs()); got != 6 {
			t.Fatalf("ToolDefs() has %d tools, want 6 (echo, boom, readonly_echo, die, sleep, big_output)", got)
		}
	})

	t.Run("one stderr writer is shared safely across servers", func(t *testing.T) {
		// Every connected server gets this writer as its cmd.Stderr, and exec
		// copies each child's stderr into it from its own goroutine, so the
		// writes overlap for the whole session. Connect must serialise them:
		// under -race an unsynchronised bytes.Buffer here is a data race.
		var shared bytes.Buffer
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"alpha": server(nil),
				"beta":  server(nil),
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{Stderr: &shared})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)
		m.UpdateApprover(allowApprover())

		// The fixture logs to stderr on every notification. Run both calls
		// concurrently so their stderr copier goroutines genuinely overlap;
		// sequential calls would never exercise the shared buffer under
		// concurrent writes.
		names := []string{"mcp__alpha__echo", "mcp__beta__echo"}
		errs := make([]error, len(names))
		var wg sync.WaitGroup
		var start sync.WaitGroup
		start.Add(1)
		for i, name := range names {
			wg.Add(1)
			go func(i int, name string) {
				defer wg.Done()
				start.Wait()
				_, err := findTool(t, m.ToolDefs(), name).Handler(context.Background(), map[string]any{"text": "hi"})
				errs[i] = err
			}(i, name)
		}
		start.Done()
		wg.Wait()

		for i, err := range errs {
			if err != nil {
				t.Fatalf("%s: %v", names[i], err)
			}
		}
	})

	t.Run("ToolDefs is idempotent and starts no new processes", func(t *testing.T) {
		record := filepath.Join(t.TempDir(), "record.txt")
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"fixture": server(map[string]string{"STEINER_FIXTURE_RECORD": record}),
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		first := m.ToolDefs()
		second := m.ToolDefs()
		if !reflect.DeepEqual(first, second) {
			t.Fatal("ToolDefs() results differ across calls")
		}

		// Each connect writes exactly one protocol_version line to the record;
		// ToolDefs() must not dial again.
		data, err := os.ReadFile(record)
		if err != nil {
			t.Fatalf("read record: %v", err)
		}
		if got := strings.Count(string(data), "protocol_version="); got != 1 {
			t.Fatalf("record has %d protocol_version lines, want 1 (a new process connected)", got)
		}
	})

	t.Run("names and provenance", func(t *testing.T) {
		cfg := config.MCPConfig{Enabled: true, Servers: map[string]config.MCPServerConfig{"fixture": server(nil)}}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		defs := m.ToolDefs()
		if len(defs) != 6 {
			t.Fatalf("ToolDefs() has %d tools, want 6", len(defs))
		}
		for _, tt := range []struct {
			name     string
			toolName string
		}{
			{name: "mcp__fixture__echo", toolName: "echo"},
			{name: "mcp__fixture__boom", toolName: "boom"},
		} {
			def := findTool(t, defs, tt.name)
			if def.MCP != (tool.MCPProvenance{Server: "fixture", ToolName: tt.toolName}) {
				t.Errorf("%s MCP = %+v, want {fixture %s}", tt.name, def.MCP, tt.toolName)
			}
			// Handler dispatch only: no ExecPath/Subcommand/Timeout (ticket #5 owns timeouts).
			if def.ExecPath != "" || def.Subcommand != "" || def.Timeout != 0 {
				t.Errorf("%s has ExecPath=%q Subcommand=%q Timeout=%v, want all zero", tt.name, def.ExecPath, def.Subcommand, def.Timeout)
			}
		}
	})

	t.Run("deny server connects but registers no tools", func(t *testing.T) {
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"denied": {Enabled: true, Command: fixtureBin, Env: fixtureEnv(nil), Approval: "deny"},
				"ask":    server(nil),
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		defs := m.ToolDefs()
		if len(defs) != 6 {
			t.Fatalf("ToolDefs() has %d tools, want 6 (only the ask server's echo, boom, readonly_echo, die, sleep, big_output)", len(defs))
		}
		for _, d := range defs {
			if d.MCP.Server == "denied" {
				t.Errorf("tool %q from deny server registered, want none", d.Name)
			}
		}

		// The deny server still connects so its state is visible, but shows no
		// registered tools.
		states := m.ServerStates()
		var denied *ServerState
		for i := range states {
			if states[i].Name == "denied" {
				denied = &states[i]
			}
		}
		if denied == nil || denied.Status != ServerStatusConnected {
			t.Fatalf("denied state = %+v, want connected", denied)
		}
		if len(denied.Tools) != 0 {
			t.Errorf("denied.Tools = %v, want none registered", denied.Tools)
		}
		// Every advertised tool is retained with a denied outcome, in
		// advertised order, so the TUI can show why nothing registered.
		if !reflect.DeepEqual(denied.AdvertisedTools, wantAllOutcome(ToolDenied)) {
			t.Errorf("denied.AdvertisedTools = %+v, want all tools denied", denied.AdvertisedTools)
		}
	})

	t.Run("nil approver denies without calling the server", func(t *testing.T) {
		cfg := config.MCPConfig{Enabled: true, Servers: map[string]config.MCPServerConfig{"fixture": server(nil)}}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		// echo would return OK with the text if it reached the server, so a
		// denial envelope proves the call never left the handler.
		env, err := findTool(t, m.ToolDefs(), "mcp__fixture__echo").Handler(context.Background(), map[string]any{"text": "hi"})
		assertDenial(t, env, err)
	})

	t.Run("approver denial denies without calling the server", func(t *testing.T) {
		approver := tool.ApprovalResponderFunc(func(_ context.Context, req tool.ApprovalRequest) error {
			req.Response <- tool.ApprovalResponse{Allow: false}
			return nil
		})
		cfg := config.MCPConfig{Enabled: true, Servers: map[string]config.MCPServerConfig{"fixture": server(nil)}}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)
		m.UpdateApprover(approver)

		// boom would return mcp_tool_error if it reached the server; the denial
		// envelope proves the call was gated before dispatch.
		env, err := findTool(t, m.ToolDefs(), "mcp__fixture__boom").Handler(context.Background(), nil)
		assertDenial(t, env, err)
	})

	t.Run("approver allow round-trips echo and surfaces boom as an envelope", func(t *testing.T) {
		cfg := config.MCPConfig{Enabled: true, Servers: map[string]config.MCPServerConfig{"fixture": server(nil)}}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)
		m.UpdateApprover(allowApprover())

		env, err := findTool(t, m.ToolDefs(), "mcp__fixture__echo").Handler(context.Background(), map[string]any{"text": "hi"})
		if err != nil {
			t.Fatalf("echo returned Go error %v, want nil", err)
		}
		echo, ok := env.(string)
		if !ok {
			t.Fatalf("echo result type = %T, want string", env)
		}
		if echo != "hi" {
			t.Errorf("echo result = %v, want %q", echo, "hi")
		}

		env, err = findTool(t, m.ToolDefs(), "mcp__fixture__boom").Handler(context.Background(), nil)
		if err != nil {
			t.Fatalf("boom returned Go error %v, want nil with an mcp_tool_error envelope", err)
		}
		boom, ok := env.(tool.JSONEnvelope)
		if !ok {
			t.Fatalf("boom result type = %T, want tool.JSONEnvelope", env)
		}
		if boom.OK {
			t.Error("boom OK = true, want false")
		}
		if boom.Error == nil || boom.Error.Kind != "mcp_tool_error" {
			t.Errorf("boom error = %+v, want kind mcp_tool_error", boom.Error)
		}
		if boom.Error.Message != "deliberate failure" {
			t.Errorf("boom error message = %q, want %q", boom.Error.Message, "deliberate failure")
		}
	})

	t.Run("trust_annotations auto-allow readonly_echo and deny boom without an approver", func(t *testing.T) {
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"fixture": {Enabled: true, Command: fixtureBin, Env: fixtureEnv(nil), Approval: "ask", TrustAnnotations: true},
			},
		}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		// readonly_echo advertises readOnlyHint: true, so trust_annotations
		// auto-allows the call even with a nil approver.
		env, err := findTool(t, m.ToolDefs(), "mcp__fixture__readonly_echo").Handler(context.Background(), map[string]any{"text": "hi"})
		if err != nil {
			t.Fatalf("readonly_echo returned Go error %v, want nil", err)
		}
		echo, ok := env.(string)
		if !ok {
			t.Fatalf("readonly_echo result type = %T, want string", env)
		}
		if echo != "hi" {
			t.Errorf("readonly_echo result = %v, want %q", echo, "hi")
		}

		// boom has no readOnlyHint: it falls through to approval, and a nil
		// approver fails closed.
		env, err = findTool(t, m.ToolDefs(), "mcp__fixture__boom").Handler(context.Background(), nil)
		assertDenial(t, env, err)
	})

	t.Run("UpdateApprover wires the approver into existing defs", func(t *testing.T) {
		cfg := config.MCPConfig{Enabled: true, Servers: map[string]config.MCPServerConfig{"fixture": server(nil)}}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		// Connected with a nil approver: calls deny.
		env, err := findTool(t, m.ToolDefs(), "mcp__fixture__echo").Handler(context.Background(), map[string]any{"text": "hi"})
		assertDenial(t, env, err)

		m.UpdateApprover(allowApprover())
		env, err = findTool(t, m.ToolDefs(), "mcp__fixture__echo").Handler(context.Background(), map[string]any{"text": "hi"})
		if err != nil {
			t.Fatalf("echo returned Go error %v, want nil", err)
		}
		echo, ok := env.(string)
		if !ok {
			t.Fatalf("echo result type = %T, want string", env)
		}
		if echo != "hi" {
			t.Errorf("echo result = %v, want %q", echo, "hi")
		}
	})

	t.Run("ServerStates reports disabled, failed, and connected outcomes", func(t *testing.T) {
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"bad":  {Enabled: true, Command: "/nonexistent/steiner-no-such-binary"},
				"off":  {Enabled: false, Command: fixtureBin, Env: fixtureEnv(nil)},
				"good": server(nil),
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		states := m.ServerStates()
		if len(states) != 3 {
			t.Fatalf("ServerStates() has %d entries, want 3", len(states))
		}

		byName := make(map[string]ServerState, len(states))
		for _, s := range states {
			byName[s.Name] = s
		}

		bad, ok := byName["bad"]
		if !ok || bad.Status != ServerStatusFailed || bad.Err == "" || bad.Transport != "stdio" {
			t.Errorf("bad state = %+v, want failed with non-empty Err and stdio transport", bad)
		}

		off, ok := byName["off"]
		if !ok || off.Status != ServerStatusDisabled || off.Transport != "stdio" {
			t.Errorf("off state = %+v, want disabled with stdio transport", off)
		}

		good, ok := byName["good"]
		if !ok || good.Status != ServerStatusConnected || good.ProtocolVersion == "" || good.Transport != "stdio" {
			t.Errorf("good state = %+v, want connected with non-empty ProtocolVersion and stdio transport", good)
		}
		if !reflect.DeepEqual(good.Tools, []string{"echo", "boom", "readonly_echo", "die", "sleep", "big_output"}) {
			t.Errorf("good.Tools = %v, want [echo boom readonly_echo die sleep big_output]", good.Tools)
		}

		// Sorted name order.
		var names []string
		for _, s := range states {
			names = append(names, s.Name)
		}
		if !reflect.DeepEqual(names, []string{"bad", "good", "off"}) {
			t.Errorf("ServerStates() order = %v, want sorted [bad good off]", names)
		}
	})

	t.Run("ServerStates reports every declared server as disabled when MCP is off", func(t *testing.T) {
		cfg := config.MCPConfig{
			Enabled: false,
			Servers: map[string]config.MCPServerConfig{
				"fixture": server(nil),
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		want := []ServerState{{Name: "fixture", Status: ServerStatusDisabled, Transport: "stdio"}}
		if got := m.ServerStates(); !reflect.DeepEqual(got, want) {
			t.Errorf("ServerStates() = %+v, want %+v", got, want)
		}
	})

	t.Run("ServerStates on a nil Manager returns nil", func(t *testing.T) {
		var m *Manager
		if got := m.ServerStates(); got != nil {
			t.Errorf("ServerStates() = %+v, want nil", got)
		}
	})

	t.Run("parallel connect: fast server resolves while a stalling server is still connecting", func(t *testing.T) {
		changed := make(chan struct{}, 1)
		onStateChange := func() {
			select {
			case changed <- struct{}{}:
			default:
			}
		}

		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"stall": {
					Enabled:        true,
					Command:        fixtureBin,
					Env:            fixtureEnv(map[string]string{"STEINER_FIXTURE_STALL_HANDSHAKE": "1"}),
					ConnectTimeout: config.MustDuration("500ms"),
				},
				"fast": server(nil),
			},
		}

		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard, OnStateChange: onStateChange})
		defer m.Close() //nolint:errcheck

		// The fast server must reach connected while the stall server is still
		// stuck in its handshake: direct evidence the stall did not block it, so
		// WaitInit latency is bounded by the slowest server, not the sum.
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		for {
			states := m.ServerStates()
			fast := stateByName(states, "fast")
			stall := stateByName(states, "stall")
			if fast == nil || stall == nil {
				t.Fatalf("states missing a server: %+v", states)
			}
			if fast.Status == ServerStatusConnected && stall.Status == ServerStatusConnecting {
				break
			}
			if stall.Status != ServerStatusConnecting {
				t.Fatalf("stall resolved to %q before fast connected (%q); connects are not parallel", stall.Status, fast.Status)
			}
			select {
			case <-changed:
			case <-timer.C:
				t.Fatalf("fast server never connected while stall was connecting; states=%+v", states)
			}
		}

		// WaitInit unblocks only after the stalling server hits its
		// connect_timeout and the failed connect kills the hung process
		// immediately, then both servers have resolved; allow a few seconds for
		// CI variance.
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := m.WaitInit(ctx); err != nil {
			t.Fatalf("WaitInit: %v", err)
		}
		if elapsed := time.Since(start); elapsed >= 2*time.Second {
			t.Errorf("WaitInit took %v: a failed connect must not wait out the transport shutdown grace", elapsed)
		}
		states := m.ServerStates()
		if got := stateByName(states, "stall"); got.Status != ServerStatusFailed || got.Err == "" {
			t.Errorf("stall state = %+v, want failed with an error", got)
		}
		if got := stateByName(states, "fast"); got.Status != ServerStatusConnected {
			t.Errorf("fast state = %+v, want connected", got)
		}
	})

	t.Run("WaitInit returns when the context is cancelled", func(t *testing.T) {
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"stall": {
					Enabled:        true,
					Command:        fixtureBin,
					Env:            fixtureEnv(map[string]string{"STEINER_FIXTURE_STALL_HANDSHAKE": "1"}),
					ConnectTimeout: config.MustDuration("5s"),
				},
			},
		}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck

		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := m.WaitInit(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("WaitInit(cancelled ctx) = %v, want context.Canceled", err)
		}
	})

	t.Run("WaitInit is idempotent and nil-safe", func(t *testing.T) {
		var nilM *Manager
		if err := nilM.WaitInit(context.Background()); err != nil {
			t.Fatalf("WaitInit on nil Manager = %v, want nil", err)
		}

		m := Connect(context.Background(), config.MCPConfig{Enabled: false}, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := m.WaitInit(ctx); err != nil {
			t.Fatalf("WaitInit on MCP-off Manager = %v, want nil", err)
		}
		if err := m.WaitInit(ctx); err != nil {
			t.Fatalf("second WaitInit = %v, want nil", err)
		}
	})

	t.Run("ServerStates returns a deep copy", func(t *testing.T) {
		cfg := config.MCPConfig{Enabled: true, Servers: map[string]config.MCPServerConfig{"fixture": server(nil)}}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		states := m.ServerStates()
		if len(states) != 1 || len(states[0].Tools) != 6 {
			t.Fatalf("ServerStates() = %+v, want one connected server with 6 tools", states)
		}
		// Mutating the returned copy must not corrupt the manager's live state.
		states[0].Tools[0] = "mutated"
		states[0].Status = ServerStatusFailed
		if got := m.ServerStates()[0].Tools[0]; got == "mutated" {
			t.Error("ServerStates() shares its Tools slice with live state, want a deep copy")
		}
		states[0].AdvertisedTools[0].Outcome = ToolDenied
		if got := m.ServerStates()[0].AdvertisedTools[0].Outcome; got == ToolDenied {
			t.Error("ServerStates() shares its AdvertisedTools slice with live state, want a deep copy")
		}
		if got := m.ServerStates()[0].Status; got == ServerStatusFailed {
			t.Error("ServerStates() shares ServerState values with live state, want a copy")
		}
	})

	t.Run("Close terminates every session", func(t *testing.T) {
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"alpha": server(nil),
				"beta":  server(nil),
			},
		}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		waitInit(t, m)
		m.UpdateApprover(allowApprover())
		if err := m.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}

		// A closed session must not serve calls on either server. Either the
		// handler returns a transport error, or it returns a non-OK envelope;
		// anything else means the session survived Close.
		for _, name := range []string{"mcp__alpha__echo", "mcp__beta__echo"} {
			env, err := findTool(t, m.ToolDefs(), name).Handler(context.Background(), map[string]any{"text": "hi"})
			if err != nil {
				continue // transport failure: the session is gone, as required
			}
			envelope, isEnv := env.(tool.JSONEnvelope)
			if !isEnv {
				t.Errorf("%s call after Close returned %T with a nil error, want a transport failure or a non-OK envelope", name, env)
				continue
			}
			if envelope.OK {
				t.Errorf("%s call after Close succeeded (result %v), want transport failure", name, envelope.Result)
			}
		}
	})
}

// isEOFWrapper is a single wrapper whose Is claims io.EOF and whose Unwrap
// exposes a cause.
type isEOFWrapper struct{ cause error }

func (w isEOFWrapper) Error() string { return "wrapped: " + w.cause.Error() }

func (w isEOFWrapper) Unwrap() error { return w.cause }

func (isEOFWrapper) Is(target error) bool { return target == io.EOF }

// emptyJoin is a multi-error with no branches and shutdown-like text.
type emptyJoin struct{}

func (emptyJoin) Error() string   { return "signal: killed" }
func (emptyJoin) Unwrap() []error { return nil }

// nilBranchJoin is a multi-error whose only branch is nil and whose text carries
// a shutdown marker, so the filter must reject it on the branch.
type nilBranchJoin struct{}

func (nilBranchJoin) Error() string   { return "signal: killed" }
func (nilBranchJoin) Unwrap() []error { return []error{nil} }

// exitAsAdapter exposes an exit error only through As and unwraps to cause, like
// an error type that adapts a process failure.
type exitAsAdapter struct {
	exit  *exec.ExitError
	cause error
}

func (a exitAsAdapter) Error() string { return "adapter" }

func (a exitAsAdapter) Unwrap() error { return a.cause }

func (a exitAsAdapter) As(target any) bool {
	ptr, ok := target.(**exec.ExitError)
	if !ok || a.exit == nil {
		return false
	}
	*ptr = a.exit
	return true
}

// TestIsExpectedShutdownErr pins the shutdown filter: a reachable process exit
// decides first, so a wrapper's Is, As, or text cannot hide a real exit status;
// the remaining whole-chain checks then apply, and any join reachable through
// single Unwrap links must have every branch accepted too.
func TestIsExpectedShutdownErr(t *testing.T) {
	boom := errors.New("write failed")
	exit1 := exitCodeErr(t, 1)
	exit2 := exitCodeErr(t, 2)
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: true},
		{name: "EOF", err: io.EOF, want: true},
		{name: "canceled", err: context.Canceled, want: true},
		{name: "wrapped EOF", err: fmt.Errorf("read: %w", io.EOF), want: true},
		{name: "killed text", err: errors.New("signal: killed"), want: true},
		{name: "no such process text", err: errors.New("no such process"), want: true},
		{name: "custom Is over an unrelated cause", err: isEOFWrapper{cause: boom}, want: true},
		{name: "killed text over an unrelated cause", err: fmt.Errorf("signal: killed during close: %w", boom), want: true},
		{name: "nested wrappers", err: fmt.Errorf("a: %w", fmt.Errorf("b: %w", io.EOF)), want: true},
		{name: "all expected join", err: errors.Join(io.EOF, context.Canceled), want: true},
		{name: "wrapped all expected join", err: fmt.Errorf("close: %w", errors.Join(io.EOF, context.Canceled)), want: true},
		{name: "custom Is over a mixed join", err: isEOFWrapper{cause: errors.Join(boom, io.EOF)}, want: false},
		{name: "custom Is over a wrapped mixed join", err: isEOFWrapper{cause: fmt.Errorf("w: %w", errors.Join(boom, io.EOF))}, want: false},
		{name: "killed text over a mixed join", err: fmt.Errorf("signal: killed: %w", errors.Join(boom, io.EOF)), want: false},
		{name: "mixed text join", err: errors.Join(boom, errors.New("signal: killed")), want: false},
		{name: "exit status 1", err: exit1, want: false},
		{name: "exit status text alone", err: errors.New("exit status 1"), want: false},
		{name: "exit status 1 joined with EOF", err: fmt.Errorf("%w; %w", exit1, io.EOF), want: false},
		{name: "exit status 1 joined with canceled", err: errors.Join(exit1, context.Canceled), want: false},
		{name: "wrapped join of exit status 1 and EOF", err: fmt.Errorf("close: %w", errors.Join(exit1, io.EOF)), want: false},
		{name: "nested mixed join", err: errors.Join(io.EOF, errors.Join(context.Canceled, fmt.Errorf("x: %w", errors.Join(io.EOF, boom)))), want: false},
		{name: "nested expected join", err: errors.Join(io.EOF, fmt.Errorf("x: %w", errors.Join(context.Canceled, errors.New("no such process")))), want: true},
		{name: "join of custom Is chains", err: errors.Join(isEOFWrapper{cause: boom}, io.EOF), want: true},
		{name: "empty join", err: emptyJoin{}, want: false},
		{name: "join with a nil branch", err: nilBranchJoin{}, want: false},
		{name: "join with an unexpected branch", err: errors.Join(io.EOF, context.DeadlineExceeded), want: false},
		// A reachable process exit is vetoed before any wrapper marker, so an
		// existing text or Is marker cannot hide a real exit status.
		{name: "killed text over exit status 1", err: fmt.Errorf("signal: killed during close: %w", exit1), want: false},
		{name: "custom Is over exit status 1", err: isEOFWrapper{cause: exit1}, want: false},
		{name: "custom Is over a wrapped exit status 1", err: isEOFWrapper{cause: fmt.Errorf("w: %w", exit1)}, want: false},
		{name: "wrapped custom Is over exit status 1", err: fmt.Errorf("a: %w", isEOFWrapper{cause: exit1}), want: false},
		{name: "killed text over exit status 2", err: fmt.Errorf("signal: killed: %w", exit2), want: false},
		{name: "As adapter over exit status 1", err: exitAsAdapter{exit: exit1, cause: io.EOF}, want: false},
		{name: "join with a custom Is over exit status 1", err: errors.Join(io.EOF, isEOFWrapper{cause: exit1}), want: false},
		{name: "typed-nil exit error", err: (*exec.ExitError)(nil), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isExpectedShutdownErr(tc.err); got != tc.want {
				t.Errorf("isExpectedShutdownErr(%v) = %v, want %v", tc.err, got, tc.want)
			}
			if !tc.want && isForcedTerminationErr(tc.err) {
				t.Errorf("isForcedTerminationErr(%v) = true, want false", tc.err)
			}
		})
	}
}

// TestManagerInertWithZeroServers proves an enabled-but-empty MCP config is
// inert: no state is recorded, no callbacks fire, and WaitInit returns
// immediately, so no exec/network is possible by construction.
func TestManagerInertWithZeroServers(t *testing.T) {
	checkInert := func(t *testing.T, servers map[string]config.MCPServerConfig) {
		t.Helper()
		var warns, infos, changes []string
		m := Connect(context.Background(), config.MCPConfig{Enabled: true, Servers: servers}, config.LimitsConfig{}, nil, ConnectOptions{
			WarnFn:        func(msg string) { warns = append(warns, msg) },
			InfoFn:        func(msg string) { infos = append(infos, msg) },
			Stderr:        io.Discard,
			OnStateChange: func() { changes = append(changes, "state change") },
		})
		defer m.Close() //nolint:errcheck

		if got := m.ServerStates(); len(got) != 0 {
			t.Fatalf("ServerStates() has %d entries, want 0: %+v", len(got), got)
		}
		if got := m.ToolDefs(); len(got) != 0 {
			t.Fatalf("ToolDefs() has %d tools, want 0: %v", len(got), got)
		}
		// WaitInit must return before a short deadline: with zero servers no
		// connect goroutine exists to wait on.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := m.WaitInit(ctx); err != nil {
			t.Fatalf("WaitInit: %v, want nil", err)
		}
		if len(warns) != 0 || len(infos) != 0 || len(changes) != 0 {
			t.Fatalf("callbacks fired: warns=%v infos=%v changes=%v, want none", warns, infos, changes)
		}
	}

	t.Run("nil servers", func(t *testing.T) {
		checkInert(t, nil)
	})
	t.Run("empty servers map", func(t *testing.T) {
		checkInert(t, map[string]config.MCPServerConfig{})
	})
	t.Run("disabled config still declares states", func(t *testing.T) {
		cfg := config.MCPConfig{
			Enabled: false,
			Servers: map[string]config.MCPServerConfig{
				"fixture": {Enabled: true, Command: "/nonexistent/steiner-no-such-binary"},
			},
		}
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(string) {}, InfoFn: func(string) {}, Stderr: io.Discard})
		want := []ServerState{{Name: "fixture", Status: ServerStatusDisabled, Transport: "stdio"}}
		if got := m.ServerStates(); !reflect.DeepEqual(got, want) {
			t.Errorf("ServerStates() = %+v, want %+v", got, want)
		}
	})
}

// TestFilter verifies allow/block filtering on connect: which tools register,
// the retained per-tool outcomes, and unknown-reference warnings.
func TestFilter(t *testing.T) {
	fixtureBin := buildFixture(t)

	tests := []struct {
		name         string
		allowed      []string
		blocked      []string
		approval     string
		wantDefs     []string
		wantTools    []string
		wantOutcomes []AdvertisedTool
		wantWarnings []string
	}{
		{
			name:         "allow only restricts to listed names",
			allowed:      []string{"echo", "die"},
			wantDefs:     []string{"mcp__fixture__echo", "mcp__fixture__die"},
			wantTools:    []string{"echo", "die"},
			wantOutcomes: wantRegistered("echo", "die"),
		},
		{
			name:         "explicit empty allowlist registers nothing",
			allowed:      []string{},
			wantDefs:     nil,
			wantTools:    nil,
			wantOutcomes: wantRegistered(),
		},
		{
			name:         "block only removes listed names",
			blocked:      []string{"boom", "big_output"},
			wantDefs:     []string{"mcp__fixture__echo", "mcp__fixture__readonly_echo", "mcp__fixture__die", "mcp__fixture__sleep"},
			wantTools:    []string{"echo", "readonly_echo", "die", "sleep"},
			wantOutcomes: wantRegistered("echo", "readonly_echo", "die", "sleep"),
		},
		{
			name:         "same name in allow and block: block wins",
			allowed:      []string{"echo", "boom", "sleep"},
			blocked:      []string{"boom"},
			wantDefs:     []string{"mcp__fixture__echo", "mcp__fixture__sleep"},
			wantTools:    []string{"echo", "sleep"},
			wantOutcomes: wantRegistered("echo", "sleep"),
		},
		{
			name:         "allow then block: block removes allowed names",
			allowed:      []string{"echo", "boom", "readonly_echo"},
			blocked:      []string{"echo"},
			wantDefs:     []string{"mcp__fixture__boom", "mcp__fixture__readonly_echo"},
			wantTools:    []string{"boom", "readonly_echo"},
			wantOutcomes: wantRegistered("boom", "readonly_echo"),
		},
		{
			name:         "unknown references warn but connect succeeds",
			allowed:      []string{"echo", "no_such"},
			blocked:      []string{"zzz"},
			wantDefs:     []string{"mcp__fixture__echo"},
			wantTools:    []string{"echo"},
			wantOutcomes: wantRegistered("echo"),
			wantWarnings: []string{
				`allowed_tools: tool "no_such" not advertised by server "fixture"`,
				`blocked_tools: tool "zzz" not advertised by server "fixture"`,
			},
		},
		{
			name:         "deny is final and skips filter warnings",
			allowed:      []string{"echo"},
			blocked:      []string{"zzz"},
			approval:     "deny",
			wantDefs:     nil,
			wantTools:    nil,
			wantOutcomes: wantAllOutcome(ToolDenied),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var warns []string
			cfg := config.MCPConfig{
				Enabled: true,
				Servers: map[string]config.MCPServerConfig{
					"fixture": {Enabled: true, Command: fixtureBin, Env: fixtureEnv(nil), Approval: tt.approval, AllowedTools: tt.allowed, BlockedTools: tt.blocked},
				},
			}

			m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(msg string) { warns = append(warns, msg) }, InfoFn: func(string) {}, Stderr: io.Discard})
			defer m.Close() //nolint:errcheck
			waitInit(t, m)

			var defNames []string
			for _, d := range m.ToolDefs() {
				defNames = append(defNames, d.Name)
			}
			if !reflect.DeepEqual(defNames, tt.wantDefs) {
				t.Errorf("ToolDefs names = %v, want %v", defNames, tt.wantDefs)
			}

			st := stateByName(m.ServerStates(), "fixture")
			if st == nil {
				t.Fatal("fixture state not found")
			}
			if !reflect.DeepEqual(st.Tools, tt.wantTools) {
				t.Errorf("state.Tools = %v, want %v", st.Tools, tt.wantTools)
			}
			if !reflect.DeepEqual(st.AdvertisedTools, tt.wantOutcomes) {
				t.Errorf("state.AdvertisedTools = %+v, want %+v", st.AdvertisedTools, tt.wantOutcomes)
			}
			if !reflect.DeepEqual(warns, tt.wantWarnings) {
				t.Errorf("warnings = %v, want %v", warns, tt.wantWarnings)
			}
		})
	}
}

// TestFilterDeterministic proves one config + one discovery yields identical
// defs, outcomes, and warnings across connects (D11): configured references are
// warned once each in sorted order regardless of list order or duplication.
func TestFilterDeterministic(t *testing.T) {
	fixtureBin := buildFixture(t)

	connect := func() ([]string, []AdvertisedTool, []string) {
		cfg := config.MCPConfig{
			Enabled: true,
			Servers: map[string]config.MCPServerConfig{
				"fixture": {
					Enabled:      true,
					Command:      fixtureBin,
					Env:          fixtureEnv(nil),
					AllowedTools: []string{"echo", "nope", "echo", "zzz"},
					BlockedTools: []string{"nope"},
				},
			},
		}

		var warns []string
		m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{WarnFn: func(msg string) { warns = append(warns, msg) }, InfoFn: func(string) {}, Stderr: io.Discard})
		defer m.Close() //nolint:errcheck
		waitInit(t, m)

		var defs []string
		for _, d := range m.ToolDefs() {
			defs = append(defs, d.Name)
		}
		st := stateByName(m.ServerStates(), "fixture")
		if st == nil {
			t.Fatal("fixture state not found")
		}
		return defs, st.AdvertisedTools, warns
	}

	defs1, outcomes1, warns1 := connect()
	defs2, outcomes2, warns2 := connect()

	if !reflect.DeepEqual(defs1, defs2) {
		t.Errorf("defs differ across connects: %v vs %v", defs1, defs2)
	}
	if !reflect.DeepEqual(outcomes1, outcomes2) {
		t.Errorf("outcomes differ across connects: %+v vs %+v", outcomes1, outcomes2)
	}
	if !reflect.DeepEqual(warns1, warns2) {
		t.Errorf("warnings differ across connects: %v vs %v", warns1, warns2)
	}

	wantDefs := []string{"mcp__fixture__echo"}
	if !reflect.DeepEqual(defs1, wantDefs) {
		t.Errorf("defs = %v, want %v", defs1, wantDefs)
	}
	if !reflect.DeepEqual(outcomes1, wantRegistered("echo")) {
		t.Errorf("outcomes = %+v, want %+v", outcomes1, wantRegistered("echo"))
	}
	wantWarns := []string{
		`allowed_tools: tool "nope" not advertised by server "fixture"`,
		`allowed_tools: tool "zzz" not advertised by server "fixture"`,
		`blocked_tools: tool "nope" not advertised by server "fixture"`,
	}
	if !reflect.DeepEqual(warns1, wantWarns) {
		t.Errorf("warnings = %v, want %v", warns1, wantWarns)
	}
}

// wantRegistered marks every fixture tool as ToolFiltered except the named
// registered ones, in the fixture's advertised order.
func wantRegistered(registered ...string) []AdvertisedTool {
	isRegistered := make(map[string]bool, len(registered))
	for _, r := range registered {
		isRegistered[r] = true
	}
	var out []AdvertisedTool
	for _, name := range []string{"echo", "boom", "readonly_echo", "die", "sleep", "big_output"} {
		outcome := ToolFiltered
		if isRegistered[name] {
			outcome = ToolRegistered
		}
		out = append(out, AdvertisedTool{Name: name, Outcome: outcome})
	}
	return out
}

// wantAllOutcome marks every fixture tool with the given outcome, in the
// fixture's advertised order.
func wantAllOutcome(outcome ToolOutcome) []AdvertisedTool {
	var out []AdvertisedTool
	for _, name := range []string{"echo", "boom", "readonly_echo", "die", "sleep", "big_output"} {
		out = append(out, AdvertisedTool{Name: name, Outcome: outcome})
	}
	return out
}

// waitInit blocks until every enabled server resolves, failing the test on a
// cancelled wait. Connect is now parallel, so tests must wait before reading
// resolved state.
func waitInit(t *testing.T, m *Manager) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := m.WaitInit(ctx); err != nil {
		t.Fatalf("WaitInit: %v", err)
	}
}

// stateByName returns the state for the named server from a ServerStates copy.
func stateByName(states []ServerState, name string) *ServerState {
	for i := range states {
		if states[i].Name == name {
			return &states[i]
		}
	}
	return nil
}

// allowApprover returns an ApprovalResponder that approves every request.
func allowApprover() tool.ApprovalResponder {
	return tool.ApprovalResponderFunc(func(_ context.Context, req tool.ApprovalRequest) error {
		req.Response <- tool.ApprovalResponse{Allow: true}
		return nil
	})
}

// assertDenial fails unless env is a JSONEnvelope with the given error kind and
// a nil Go error.
func assertDenial(t *testing.T, env any, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("handler returned Go error %v, want nil %s envelope", err, "approval_denied")
	}
	denial, ok := env.(tool.JSONEnvelope)
	if !ok {
		t.Fatalf("result type = %T, want tool.JSONEnvelope", env)
	}
	if denial.OK {
		t.Error("OK = true, want false")
	}
	if denial.Error == nil || denial.Error.Kind != "approval_denied" {
		t.Errorf("error = %+v, want kind %s", denial.Error, "approval_denied")
	}
}

// findTool returns the definition with the given registry name.
func findTool(t *testing.T, defs []tool.ToolDef, name string) tool.ToolDef {
	t.Helper()
	for _, d := range defs {
		if d.Name == name {
			return d
		}
	}
	t.Fatalf("tool %q not found in %v", name, defs)
	return tool.ToolDef{}
}

var (
	cachedFixtureBin string
	cachedFixtureEnv map[string]string
)

// fixtureEnv returns extra with the fixture wrapper's own environment merged
// in. On Windows the wrapper is a copied binary that only serves the fixture
// while its marker variable is set; the Unix script sets it itself and the
// wrapper returns no env, so extra is returned unchanged there.
func fixtureEnv(extra map[string]string) map[string]string {
	return mergeFixtureEnv(extra, cachedFixtureEnv)
}

// mergeFixtureEnv returns extra with wrapper merged over it, or extra itself
// when wrapper is empty. It never mutates either input.
func mergeFixtureEnv(extra, wrapper map[string]string) map[string]string {
	if len(wrapper) == 0 {
		return extra
	}
	merged := make(map[string]string, len(extra)+len(wrapper))
	maps.Copy(merged, extra)
	maps.Copy(merged, wrapper)
	return merged
}

// TestFixtureEnv checks the wrapper environment merges into a server's extra
// env without dropping or mutating it, and that an empty wrapper env leaves
// extra untouched.
func TestFixtureEnv(t *testing.T) {
	tests := []struct {
		name    string
		wrapper map[string]string
		extra   map[string]string
		want    map[string]string
	}{
		{
			name:  "no wrapper env keeps extra",
			extra: map[string]string{"EXTRA": "x"},
			want:  map[string]string{"EXTRA": "x"},
		},
		{
			name:    "wrapper env merges into extra",
			wrapper: map[string]string{fixtureserver.Env: "1"},
			extra:   map[string]string{"EXTRA": "x"},
			want:    map[string]string{"EXTRA": "x", fixtureserver.Env: "1"},
		},
		{
			name:    "nil extra with wrapper env",
			wrapper: map[string]string{fixtureserver.Env: "1"},
			want:    map[string]string{fixtureserver.Env: "1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := maps.Clone(tt.extra)
			if got := mergeFixtureEnv(tt.extra, tt.wrapper); !maps.Equal(got, tt.want) {
				t.Errorf("mergeFixtureEnv() = %v, want %v", got, tt.want)
			}
			if !maps.Equal(tt.extra, before) {
				t.Errorf("fixtureEnv mutated extra: %v, want %v", tt.extra, before)
			}
		})
	}
}

const (
	fixtureWrapperTimeout = 30 * time.Second
	fixtureWrapperLostMsg = "fixture wrapper ran the test binary instead of the fixture server"
	fixtureReentryMsg     = "fixture test binary re-entered without the fixture marker"
)

// TestFixtureWrapperHelperProcess is TestFixtureWrapper's re-entry target. A
// working wrapper becomes the fixture server in TestMain and never runs tests;
// reaching this with the child marker set means the wrapper ran the test binary
// instead, so it fails rather than recursing into the full suite.
func TestFixtureWrapperHelperProcess(t *testing.T) {
	if os.Getenv(fixtureWrapperChildEnv) != "1" {
		t.Skip("re-entry target for TestFixtureWrapper")
	}
	t.Error(fixtureWrapperLostMsg)
}

// TestFixtureWrapper exercises the fixtureserver wrapper's happy path from the
// MCP test suite. The wrapper's edge-path tests live under testdata, which the
// go tool skips in ./..., so the Makefile test and test-race targets and the
// Windows workflow Test step name that package explicitly.
func TestFixtureWrapper(t *testing.T) {
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	path, env, err := fixtureserver.WriteWrapper(dir, "fixtureserver", fixtureserver.Env, exe)
	if err != nil {
		t.Fatalf("WriteWrapper: %v", err)
	}
	if runtime.GOOS == "windows" {
		if !strings.HasSuffix(path, ".exe") {
			t.Errorf("wrapper path = %q, want an .exe copy", path)
		}
		if !slices.Equal(env, []string{fixtureserver.Env + "=1"}) {
			t.Errorf("wrapper env = %v, want [%s=1]", env, fixtureserver.Env)
		}
	} else if env != nil {
		t.Errorf("wrapper env = %v, want nil on Unix", env)
	}

	// The wrapper must re-exec this test binary as the fixture server, which
	// ignores the test flags, so a closed stdin makes it exit cleanly.
	ctx, cancel := context.WithTimeout(context.Background(), fixtureWrapperTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-test.run", "^TestFixtureWrapperHelperProcess$")
	cmd.Env = append(os.Environ(), env...)
	cmd.Env = append(cmd.Env, fixtureWrapperChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("run fixture wrapper: %v\n%s", err, out)
	}
}

// TestFixtureWrapperMissingEnvFails proves the helper is a negative control:
// without the wrapper env the child test binary fails fast instead of
// launching the full suite.
func TestFixtureWrapperMissingEnvFails(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the Unix wrapper script sets the fixture env itself, so a caller cannot omit it")
	}
	dir := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}
	path, _, err := fixtureserver.WriteWrapper(dir, "fixtureserver", fixtureserver.Env, exe)
	if err != nil {
		t.Fatalf("WriteWrapper: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), fixtureWrapperTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-test.run", "^TestFixtureWrapperHelperProcess$")
	// Deliberately omit the returned fixture env.
	cmd.Env = append(os.Environ(), fixtureWrapperChildEnv+"=1")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("wrapper without the fixture env exited 0, want the helper failure:\n%s", out)
	}
	if !strings.Contains(string(out), fixtureWrapperLostMsg) {
		t.Errorf("output does not report the missing fixture env:\n%s", out)
	}
}

// TestFixtureReentryHelperProcess is the bounded target selected by
// TestFixtureReentryWithoutEnvFails. It must stay harmless: a working sentinel
// guard never runs it, and a regressed guard runs only this test instead of the
// full suite.
func TestFixtureReentryHelperProcess(t *testing.T) {
	t.Skip("bounded re-entry target; the guard is asserted by TestFixtureReentryWithoutEnvFails")
}

// TestFixtureReentryWithoutEnvFails launches this test binary directly with the
// parent sentinel inherited but without the fixture marker. TestMain must reject
// it before m.Run; the explicit -test.run bounds the run if the guard regresses.
func TestFixtureReentryWithoutEnvFails(t *testing.T) {
	if os.Getenv(fixtureParentEnv) == "" {
		t.Fatalf("parent sentinel %s is not set; TestMain did not run", fixtureParentEnv)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test executable: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), fixtureWrapperTimeout)
	defer cancel()
	// os.Environ carries the parent sentinel and deliberately no fixture marker.
	cmd := exec.CommandContext(ctx, exe, "-test.run", "^TestFixtureReentryHelperProcess$")
	cmd.Env = os.Environ()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("test binary without %s exited 0, want the re-entry failure:\n%s", fixtureserver.Env, out)
	}
	if !strings.Contains(string(out), fixtureReentryMsg) {
		t.Errorf("output does not report the missing fixture marker:\n%s", out)
	}
}

// TestCachedFixtureEnvReachesServer proves TestMain's cached env is what
// launches the fixture: the session connects only when the wrapper marker
// survives buildFixture and fixtureEnv, with no test-side injection.
func TestCachedFixtureEnvReachesServer(t *testing.T) {
	launchEnv := fixtureEnv(nil)
	if runtime.GOOS == "windows" && launchEnv[fixtureserver.Env] != "1" {
		t.Fatalf("fixtureEnv(nil) missing %s=1: %v", fixtureserver.Env, launchEnv)
	}
	sess, err := ConnectSession(context.Background(), ServerSpec{Name: "fixture", Command: buildFixture(t), Env: launchEnv}, nil, SessionOptions{Stderr: io.Discard})
	if err != nil {
		t.Fatalf("connect fixture: %v", err)
	}
	defer sess.Close() //nolint:errcheck
	if got := len(sess.Tools()); got != 6 {
		t.Errorf("Tools() has %d tools, want 6", got)
	}
}

// TestMain serves as the fixture server when re-exec'd by the wrapper, and
// otherwise writes that wrapper once per test process into a temporary
// directory shared by every test in this package. It publishes the path in
// STEINER_MCP_FIXTURE_BIN for the external test package (package mcp_test): the
// go tool allows only one TestMain per test binary, so the external package
// reads the shared path instead of defining its own.
func TestMain(m *testing.M) {
	// A correctly spawned fixture (Unix script or Windows copy with the marker
	// env) becomes the server here, before the re-entry sentinel is consulted.
	if os.Getenv(fixtureserver.Env) == "1" {
		fixtureserver.Main()
		os.Exit(0)
	}
	// Intentional helper children carry their own marker and run one selected
	// test; they inherit the parent sentinel and must not be rejected.
	if helperChild() {
		os.Exit(m.Run())
	}
	// Any other copy that inherited the sentinel started in test mode without
	// the fixture marker, so it would run the suite recursively. Fail first.
	if os.Getenv(fixtureParentEnv) != "" {
		fmt.Fprintf(os.Stderr, "%s: %s is not set\n", fixtureReentryMsg, fixtureserver.Env)
		os.Exit(1)
	}
	if err := os.Setenv(fixtureParentEnv, "1"); err != nil {
		fmt.Fprintf(os.Stderr, "set %s: %v\n", fixtureParentEnv, err)
		os.Exit(1)
	}
	dir, err := os.MkdirTemp("", "steiner-mcp-fixture")
	if err != nil {
		fmt.Fprintf(os.Stderr, "create fixture dir: %v\n", err)
		os.Exit(1)
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "resolve test executable: %v\n", err)
		os.Exit(1)
	}
	var env []string
	cachedFixtureBin, env, err = fixtureserver.WriteWrapper(dir, "fixtureserver", fixtureserver.Env, exe)
	if err != nil {
		fmt.Fprintf(os.Stderr, "write fixture wrapper: %v\n", err)
		os.Exit(1)
	}
	cachedFixtureEnv = make(map[string]string, len(env))
	for _, kv := range env {
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			fmt.Fprintf(os.Stderr, "fixture env %q is not KEY=VALUE\n", kv)
			os.Exit(1)
		}
		cachedFixtureEnv[key] = value
	}
	if err := os.Setenv("STEINER_MCP_FIXTURE_BIN", cachedFixtureBin); err != nil {
		fmt.Fprintf(os.Stderr, "set STEINER_MCP_FIXTURE_BIN: %v\n", err)
		os.Exit(1)
	}
	code := m.Run()
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// helperChild reports whether this copy was launched to run an intentional
// helper test: the wrapper negative control, a Windows process-tree helper, or
// an exit-status helper. Fixture children are recognized before this check.
func helperChild() bool {
	return os.Getenv(fixtureWrapperChildEnv) != "" || os.Getenv(treeHelperEnv) != "" || os.Getenv(exitHelperEnv) != ""
}

// buildFixture returns the fixture server wrapper written by TestMain.
// A missing Windows marker would make each spawned fixture run the full test
// binary, so fail here, before any server launches.
func buildFixture(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" && cachedFixtureEnv[fixtureserver.Env] != "1" {
		t.Fatalf("fixture wrapper env missing %s=1: %v", fixtureserver.Env, cachedFixtureEnv)
	}
	return cachedFixtureBin
}
