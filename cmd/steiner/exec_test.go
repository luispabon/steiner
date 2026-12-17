package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/evt"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

func TestExecModeReadsPromptFromStdin(t *testing.T) {
	oldBuildRuntime := buildRuntime
	t.Cleanup(func() { buildRuntime = oldBuildRuntime })

	var stdout, stderr bytes.Buffer
	buildRuntime = func(_ context.Context, _ *cobra.Command, _ *cliFlags) (cliRuntime, error) {
		cfg := testRuntimeConfig("test-model")
		return cliRuntime{
			cfg: cfg,
			provider: &fakeProvider{
				responses: []provider.ChatResponse{
					{
						Message: provider.Message{
							Role:    provider.MessageRoleAssistant,
							Content: "stdin answer",
						},
						FinishReason: "stop",
						Usage:        &provider.UsageStats{TotalTokens: 2},
					},
				},
			},
			registry:    tool.NewRegistry(),
			toolNames:   nil,
			skillNames:  nil,
			workDir:     t.TempDir(),
			homeDir:     t.TempDir(),
			human:       output.NewStream(&stdout),
			status:      output.NewStream(&stderr),
			events:      output.NewStream(&stdout),
			sharedInput: bufio.NewReader(strings.NewReader("fix from stdin\n")),
		}, nil
	}

	cmd := newRootCommand()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--exec"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	if got := stdout.String(); !strings.Contains(got, "stdin answer") {
		t.Fatalf("stdout = %q, want stdin answer", got)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestExecModeWiresSessionIDToPromptCacheKey(t *testing.T) {
	oldBuildRuntime := buildRuntime
	t.Cleanup(func() { buildRuntime = oldBuildRuntime })

	var capturedSessionID string
	var capturedProvider *fakeProvider
	buildRuntime = func(_ context.Context, _ *cobra.Command, _ *cliFlags) (cliRuntime, error) {
		capturedProvider = &fakeProvider{
			responses: []provider.ChatResponse{
				{
					Message: provider.Message{
						Role:    provider.MessageRoleAssistant,
						Content: "factory answer",
					},
					FinishReason: "stop",
				},
			},
		}
		cfg := testRuntimeConfig("test-model")
		return cliRuntime{
			cfg: cfg,
			providerFactory: func(_ provider.ResolvedModel, sessionID string) (provider.Provider, error) {
				capturedSessionID = sessionID
				return capturedProvider, nil
			},
			registry: tool.NewRegistry(),
			workDir:  t.TempDir(),
			homeDir:  t.TempDir(),
			human:    output.NewStream(io.Discard),
			status:   output.NewStream(io.Discard),
			events:   evt.NoopSink{},
		}, nil
	}

	cmd := newRootCommand()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--exec", "factory prompt"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if capturedSessionID == "" {
		t.Fatal("provider factory session ID is empty, want prompt cache key")
	}
	if len(capturedProvider.requests) != 1 {
		t.Fatalf("captured %d provider requests, want 1", len(capturedProvider.requests))
	}
	if got := capturedProvider.requests[0].PromptCacheKey; got != capturedSessionID {
		t.Fatalf("request PromptCacheKey = %q, want provider factory session ID %q", got, capturedSessionID)
	}
}

func TestExecMaxTurnsDedicatedFlagSemantics(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "positive flag wins", args: []string{"--exec", "--max-turns", "5", "prompt"}, want: 5},
		{name: "zero uses config", args: []string{"--exec", "prompt"}, want: 4},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldBuildRuntime := buildRuntime
			t.Cleanup(func() { buildRuntime = oldBuildRuntime })

			var runMaxTurns int
			var sawRunStarted bool
			buildRuntime = func(_ context.Context, _ *cobra.Command, _ *cliFlags) (cliRuntime, error) {
				return cliRuntime{
					cfg: testRuntimeConfig("test-model"),
					provider: &fakeProvider{responses: []provider.ChatResponse{{
						Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "done"},
						FinishReason: "stop",
					}}},
					registry: tool.NewRegistry(),
					workDir:  t.TempDir(),
					homeDir:  t.TempDir(),
					human:    output.NewStream(io.Discard),
					status:   output.NewStream(io.Discard),
					events: evt.SinkFunc(func(ev evt.Event) {
						if ev.Type != evt.EventTypeRunStarted {
							return
						}
						if payload, ok := ev.Payload.(evt.RunStartedEvent); ok {
							runMaxTurns = payload.MaxTurns
							sawRunStarted = true
						}
					}),
				}, nil
			}

			cmd := newRootCommand()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(tt.args)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if !sawRunStarted {
				t.Fatal("run_started event not observed")
			}
			if runMaxTurns != tt.want {
				t.Fatalf("run max turns = %d, want %d", runMaxTurns, tt.want)
			}
		})
	}
}

func TestExecPositiveMaxTurnsBeatsCLISetLimit(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "positive flag beats set", args: []string{"--exec", "--max-turns", "5", "--set", "limits.max_turns=9", "prompt"}, want: 5},
		{name: "set applies without flag", args: []string{"--exec", "--set", "limits.max_turns=9", "prompt"}, want: 9},
	}

	configPath := writeCLISetTestConfig(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			oldBuildRuntime := buildRuntime
			t.Cleanup(func() { buildRuntime = oldBuildRuntime })

			var runMaxTurns int
			var sawRunStarted bool
			buildRuntime = func(_ context.Context, cmd *cobra.Command, flags *cliFlags) (cliRuntime, error) {
				cfg, err := loadRuntimeConfig(cmd, flags, "")
				if err != nil {
					return cliRuntime{}, err
				}
				return cliRuntime{
					cfg: cfg,
					provider: &fakeProvider{responses: []provider.ChatResponse{{
						Message:      provider.Message{Role: provider.MessageRoleAssistant, Content: "done"},
						FinishReason: "stop",
					}}},
					registry: tool.NewRegistry(),
					workDir:  t.TempDir(),
					homeDir:  t.TempDir(),
					human:    output.NewStream(io.Discard),
					status:   output.NewStream(io.Discard),
					events: evt.SinkFunc(func(ev evt.Event) {
						if ev.Type != evt.EventTypeRunStarted {
							return
						}
						if payload, ok := ev.Payload.(evt.RunStartedEvent); ok {
							runMaxTurns = payload.MaxTurns
							sawRunStarted = true
						}
					}),
				}, nil
			}

			cmd := newRootCommand()
			cmd.SetOut(io.Discard)
			cmd.SetErr(io.Discard)
			cmd.SetArgs(append([]string{"--config", configPath}, tt.args...))
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if !sawRunStarted {
				t.Fatal("run_started event not observed")
			}
			if runMaxTurns != tt.want {
				t.Fatalf("run max turns = %d, want %d", runMaxTurns, tt.want)
			}
		})
	}
}

func TestExecModeEmptyPromptReturnsError(t *testing.T) {
	oldBuildRuntime := buildRuntime
	t.Cleanup(func() { buildRuntime = oldBuildRuntime })

	buildRuntime = func(_ context.Context, _ *cobra.Command, _ *cliFlags) (cliRuntime, error) {
		cfg := testRuntimeConfig("test-model")
		return cliRuntime{
			cfg:         cfg,
			provider:    &fakeProvider{},
			registry:    tool.NewRegistry(),
			workDir:     t.TempDir(),
			homeDir:     t.TempDir(),
			human:       output.NewStream(io.Discard),
			status:      output.NewStream(io.Discard),
			events:      evt.NoopSink{},
			sharedInput: bufio.NewReader(strings.NewReader("\n")),
		}, nil
	}

	cmd := newRootCommand()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--exec"})

	err := cmd.Execute()
	if err == nil {
		t.Fatal("Execute() error = nil, want 'exec mode requires a prompt'")
	}
	if !strings.Contains(err.Error(), "exec mode requires a prompt") {
		t.Fatalf("Execute() error = %v, want prompt required error", err)
	}
}
