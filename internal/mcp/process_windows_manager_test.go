//go:build windows

package mcp

import (
	"context"
	"io"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/luispabon/steiner/internal/config"
)

// TestWindowsManagerCloseSentinelIsExpected drives Manager.Close against a
// fixture that ignores stdin EOF, so only the Job Object sentinel can end it:
// Close must treat that exit as expected, return nil, and leave no server
// process behind.
func TestWindowsManagerCloseSentinelIsExpected(t *testing.T) {
	cfg := config.MCPConfig{
		Enabled: true,
		Servers: map[string]config.MCPServerConfig{
			"hang": {
				Enabled: true,
				Command: buildFixture(t),
				Env:     fixtureEnv(map[string]string{"STEINER_FIXTURE_HANG_ON_EOF": "1"}),
			},
		},
	}
	m := Connect(context.Background(), cfg, config.LimitsConfig{}, nil, ConnectOptions{
		WarnFn: func(string) {},
		InfoFn: func(string) {},
		Stderr: io.Discard,
	})
	waitInit(t, m)

	m.mu.Lock()
	sessions := append([]*Session(nil), m.sessions...)
	m.mu.Unlock()
	if len(sessions) != 1 {
		t.Fatalf("manager holds %d sessions, want 1", len(sessions))
	}
	sessions[0].mu.Lock()
	cmd := sessions[0].cmd
	sessions[0].mu.Unlock()
	if cmd == nil || cmd.Process == nil {
		t.Fatal("session holds no started server process")
	}
	handle := treeOpenHandle(t, cmd.Process.Pid)
	defer func() { _ = windows.CloseHandle(handle) }()

	if err := m.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	treeWaitExited(t, handle)
}
