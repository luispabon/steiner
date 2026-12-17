package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/metadata"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tui"
)

func TestVersionOutput_Styling(t *testing.T) {
	oldProfile := lipgloss.Writer.Profile
	lipgloss.Writer.Profile = colorprofile.TrueColor
	t.Cleanup(func() { lipgloss.Writer.Profile = oldProfile })

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"version"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got := stdout.String()

	for _, key := range []string{"version", "commit", "built", "go", "channel"} {
		// Find the key and extract the full line (from previous newline or start).
		idx := strings.Index(got, key)
		if idx == -1 {
			t.Errorf("output missing key %q: %q", key, got)
			continue
		}
		// Find start of line (previous newline or 0).
		lineStart := strings.LastIndex(got[:idx], "\n")
		if lineStart == -1 {
			lineStart = 0
		} else {
			lineStart++ // skip past the newline
		}
		eol := strings.Index(got[idx:], "\n")
		if eol == -1 {
			eol = len(got) - idx
		}
		line := got[lineStart : idx+eol]
		// Key should be styled with bold ANSI escape (ESC[1...).
		if !strings.Contains(line, "\x1b[1") {
			t.Errorf("key %q line should contain bold ANSI escape: %q", key, line)
		}
		// Value portion (after the key and padding) should not be bold.
		keyEnd := idx - lineStart + len(key)
		valPrefix := strings.TrimLeft(line[keyEnd:], " ")
		if strings.Contains(valPrefix, "\x1b[1") {
			t.Errorf("value after key %q should not be bold, got: %q", key, valPrefix)
		}
	}

	if !strings.Contains(got, version) {
		t.Errorf("output missing version value %q: %q", version, got)
	}

	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestCommandsVersion(t *testing.T) {
	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"version"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got := stdout.String()
	for _, key := range []string{"version", "commit", "built", "go", "channel"} {
		if !strings.Contains(got, key) {
			t.Errorf("output missing key %q: %q", key, got)
		}
	}
	if !strings.Contains(got, version) {
		t.Errorf("output missing version value %q: %q", version, got)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestVersionShort_PrintsBareVersion(t *testing.T) {
	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"version", "--short"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got := stdout.String()
	want := version + "\n"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestCommandsConfig(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.yaml")
	writeFile(t, configPath, `providers:
  local:
    type: openai_compat
    base_url: http://example/v1
models:
  profiles:
    default:
      default_model: test
  definitions:
    test:
      provider: local
      id: test-model
      retry:
        enabled: true
        max_attempts: 3
        initial_backoff: 250ms
        max_backoff: 5s
        retry_after_max: 30s
      advanced:
        limits:
          max_output_tokens: 64
          context_window: 4096
`)
	setUserHome(t, filepath.Join(tempDir, "home"))

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--config", configPath, "config"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	var got config.Config
	if err := yaml.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal config output: %v\noutput:\n%s", err, stdout.String())
	}
	if got.Models.Definitions["test"].ID != "test-model" {
		t.Fatalf("models[test].ID = %q, want test-model", got.Models.Definitions["test"].ID)
	}

	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

// TestCommandsConfigUntrustedProject pins that `steiner config` works on an
// untrusted project without prompting: it shows a "NOT trusted" header but
// still prints the project's overridden values.
func TestCommandsConfigUntrustedProject(t *testing.T) {
	oldTrustFlow := runTrustFlow
	t.Cleanup(func() { runTrustFlow = oldTrustFlow })
	runTrustFlow = func(_ context.Context, _ tui.DialogIO, _ config.ProjectInspection, opts tui.TrustFlowOptions) (tui.TrustChoice, error) {
		if opts.Prompt {
			t.Fatal("steiner config must never show the trust dialog")
		}
		return tui.TrustDeny, nil
	}

	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.yaml")
	writeFile(t, configPath, `providers:
  local:
    type: openai_compat
    base_url: http://example/v1
models:
  profiles:
    default:
      default_model: test
  definitions:
    test:
      provider: local
      id: test-model
`)
	setUserHome(t, filepath.Join(tempDir, "home"))

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--config", configPath, "config"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got := stdout.String()
	if !strings.Contains(got, "# project ") || !strings.Contains(got, " is NOT trusted") {
		t.Fatalf("output missing untrusted header: %q", got)
	}

	var parsed config.Config
	if err := yaml.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		t.Fatalf("unmarshal config output: %v\noutput:\n%s", err, got)
	}
	if parsed.Models.Definitions["test"].ID != "test-model" {
		t.Fatalf("models[test].ID = %q, want test-model", parsed.Models.Definitions["test"].ID)
	}
}

func TestCommandsConfigWriteErrors(t *testing.T) {
	setUserHome(t, t.TempDir())
	configPath := writeCLISetTestConfig(t)

	oldInspect := inspectProject
	t.Cleanup(func() { inspectProject = oldInspect })

	t.Run("store notice write failure aborts", func(t *testing.T) {
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}, nil
		}

		cmd := newRootCommand()
		var stdout bytes.Buffer
		cmd.SetOut(&stdout)
		cmd.SetErr(errorWriter{})
		cmd.SetArgs([]string{"--config", configPath, "config"})

		err := cmd.Execute()
		if err == nil {
			t.Fatal("Execute() error = nil, want a store notice write failure")
		}
		if !errors.Is(err, errWriteFailed) || !strings.Contains(err.Error(), "write store notice") {
			t.Fatalf("Execute() error = %v, want a write store notice error wrapping %v", err, errWriteFailed)
		}
		if stdout.Len() != 0 {
			t.Fatalf("stdout = %q after the store notice write failure, want empty", stdout.String())
		}
	})

	t.Run("trust notice write failure aborts", func(t *testing.T) {
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj", Trusted: false}, nil
		}

		cmd := newRootCommand()
		cmd.SetOut(errorWriter{})
		var stderr bytes.Buffer
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{"--config", configPath, "config"})

		err := cmd.Execute()
		if err == nil {
			t.Fatal("Execute() error = nil, want a trust notice write failure")
		}
		if !errors.Is(err, errWriteFailed) || !strings.Contains(err.Error(), "write trust notice") {
			t.Fatalf("Execute() error = %v, want a write trust notice error wrapping %v", err, errWriteFailed)
		}
	})
}

func TestCommandsConfigProfileFlag(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.yaml")
	writeFile(t, configPath, `providers:
  local:
    type: openai_compat
    base_url: http://example/v1
models:
  profiles:
    default:
      default_model: base
    fast:
      default_model: fast
  definitions:
    base:
      provider: local
      id: base-model
    fast:
      provider: local
      id: fast-model
`)

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--config", configPath, "--profile", "fast", "config"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got := cmd.Flag("profile").Value.String(); got != "fast" {
		t.Fatalf("profile flag = %q, want fast", got)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	unknownCmd := newRootCommand()
	unknownCmd.SetOut(&stdout)
	unknownCmd.SetErr(&stderr)
	unknownCmd.SetArgs([]string{"--config", configPath, "--profile", "missing", "config"})
	if err := unknownCmd.Execute(); err == nil || !strings.Contains(err.Error(), "profile is not defined") {
		t.Fatalf("unknown profile Execute() error = %v, want unknown profile error", err)
	}

}

const cliSetTestConfig = `providers:
  local:
    type: openai_compat
    base_url: http://example/v1
models:
  profiles:
    default:
      default_model: test
  definitions:
    test:
      provider: local
      id: test-model
    cli:
      provider: local
      id: cli-model
limits:
  max_turns: 50
`

func writeCLISetTestConfig(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, path, cliSetTestConfig)
	return path
}

func executeCLISetCommand(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return stdout.String(), stderr.String(), err
}

func parseCLISetConfigOutput(t *testing.T, out string) config.Config {
	t.Helper()
	var cfg config.Config
	if err := yaml.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatalf("unmarshal config output: %v\noutput:\n%s", err, out)
	}
	return cfg
}

func TestCommandsConfigCLISetFlagForms(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{name: "separate value", args: []string{"--set", "limits.max_turns=6"}, want: 6},
		{name: "equals form", args: []string{"--set=limits.max_turns=7"}, want: 7},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setUserHome(t, t.TempDir())
			configPath := writeCLISetTestConfig(t)
			args := append([]string{"--config", configPath}, tt.args...)
			args = append(args, "config")

			stdout, stderr, err := executeCLISetCommand(t, args...)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if stderr != "" {
				t.Fatalf("stderr = %q, want empty", stderr)
			}
			if got := parseCLISetConfigOutput(t, stdout).Limits.MaxTurns; got != tt.want {
				t.Fatalf("limits.max_turns = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestCommandsConfigCLISetPreservesValuesAndOrder(t *testing.T) {
	tests := []struct {
		name  string
		args  []string
		check func(*testing.T, config.Config)
	}{
		{
			name: "later repeated assignment wins",
			args: []string{"--set", "limits.max_turns=3", "--set", "limits.max_turns=7"},
			check: func(t *testing.T, cfg config.Config) {
				if got := cfg.Limits.MaxTurns; got != 7 {
					t.Errorf("limits.max_turns = %d, want 7", got)
				}
			},
		},
		{
			name: "earlier assignment order preserved",
			args: []string{"--set", "limits.max_turns=7", "--set", "limits.max_turns=3"},
			check: func(t *testing.T, cfg config.Config) {
				if got := cfg.Limits.MaxTurns; got != 3 {
					t.Errorf("limits.max_turns = %d, want 3", got)
				}
			},
		},
		{
			name: "comma-containing list value",
			args: []string{"--set", `paths.exclude_patterns=["**/a,b/**", "**/c/**"]`},
			check: func(t *testing.T, cfg config.Config) {
				want := []string{"**/a,b/**", "**/c/**"}
				if !slices.Equal(cfg.Paths.ExcludePatterns, want) {
					t.Errorf("paths.exclude_patterns = %#v, want %#v", cfg.Paths.ExcludePatterns, want)
				}
			},
		},
		{
			name: "list of objects",
			args: []string{"--set", `sandbox.host_mounts=[{path: /tmp/one, mode: ro}, {path: /tmp/two, mode: rw}]`},
			check: func(t *testing.T, cfg config.Config) {
				want := []config.HostMount{{Path: "/tmp/one", Mode: "ro"}, {Path: "/tmp/two", Mode: "rw"}}
				if !slices.Equal(cfg.Sandbox.HostMounts, want) {
					t.Errorf("sandbox.host_mounts = %#v, want %#v", cfg.Sandbox.HostMounts, want)
				}
			},
		},
		{
			name: "quoted model key",
			args: []string{"--set", `models.definitions."claude.4".provider=local`, "--set", `models.definitions."claude.4".id=claude-set`},
			check: func(t *testing.T, cfg config.Config) {
				got := cfg.Models.Definitions["claude.4"]
				if got.Provider != "local" || got.ID != "claude-set" {
					t.Errorf("models.definitions[claude.4] = %#v, want provider local id claude-set", got)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setUserHome(t, t.TempDir())
			configPath := writeCLISetTestConfig(t)
			args := append([]string{"--config", configPath}, tt.args...)
			args = append(args, "config")

			stdout, _, err := executeCLISetCommand(t, args...)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			tt.check(t, parseCLISetConfigOutput(t, stdout))
		})
	}
}

func TestCommandsConfigCLISetNestedExtraParamsTypes(t *testing.T) {
	setUserHome(t, t.TempDir())
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	writeFile(t, configPath, `providers:
  local:
    type: openai_compat
    base_url: http://example/v1
models:
  profiles:
    default:
      default_model: team.dev
  definitions:
    team.dev:
      provider: local
      id: team-model
`)

	stdout, _, err := executeCLISetCommand(t,
		"--config", configPath,
		"--set", `models.definitions."team.dev".extra_params={label: "false", enabled: false}`,
		"config",
	)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	extra := parseCLISetConfigOutput(t, stdout).Models.Definitions["team.dev"].ExtraParams
	if got, ok := extra["label"].(string); !ok || got != "false" {
		t.Errorf("extra_params.label = %#v, want the string %q", extra["label"], "false")
	}
	if got, ok := extra["enabled"].(bool); !ok || got {
		t.Errorf("extra_params.enabled = %#v, want the bool false", extra["enabled"])
	}
}

func TestCommandsCLISetWithoutValueNamesFlag(t *testing.T) {
	setUserHome(t, t.TempDir())
	configPath := writeCLISetTestConfig(t)

	_, _, err := executeCLISetCommand(t, "--config", configPath, "config", "--set")
	if err == nil {
		t.Fatal("Execute() error = nil, want a missing --set value error")
	}
	if got, want := err.Error(), "flag needs an argument: --set"; got != want {
		t.Fatalf("Execute() error = %q, want %q", got, want)
	}
}

func TestCommandsConfigCLISetLeavesTrustUnchanged(t *testing.T) {
	home := t.TempDir()
	setUserHome(t, home)
	t.Setenv(trustProjectConfigEnv, "")
	oldInteractive := isInteractiveTerminal
	oldTrustFlow := runTrustFlow
	t.Cleanup(func() {
		isInteractiveTerminal = oldInteractive
		runTrustFlow = oldTrustFlow
	})
	isInteractiveTerminal = func() bool { return false }
	runTrustFlow = func(_ context.Context, _ tui.DialogIO, _ config.ProjectInspection, opts tui.TrustFlowOptions) (tui.TrustChoice, error) {
		if opts.Prompt {
			t.Fatal("steiner config must never show the trust dialog")
		}
		return tui.TrustDeny, nil
	}

	projectDir := t.TempDir()
	projectConfig := filepath.Join(projectDir, ".steiner", "config.yaml")
	mustMkdirAll(t, filepath.Dir(projectConfig))
	writeFile(t, projectConfig, cliSetTestConfig)
	before, err := os.ReadFile(projectConfig)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	t.Chdir(projectDir)

	stdout, _, err := executeCLISetCommand(t, "--set", "limits.max_turns=8", "config")
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(stdout, "is NOT trusted") {
		t.Fatalf("output missing untrusted header: %q", stdout)
	}
	if got := parseCLISetConfigOutput(t, stdout).Limits.MaxTurns; got != 8 {
		t.Fatalf("limits.max_turns = %d, want 8", got)
	}

	storePath := filepath.Join(home, ".config", "steiner", "trusted_projects.json")
	if _, statErr := os.Stat(storePath); !os.IsNotExist(statErr) {
		t.Fatalf("trust store %s written by read-only config command: stat error = %v", storePath, statErr)
	}
	after, err := os.ReadFile(projectConfig)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("project config file changed while running steiner config")
	}
}

func TestCommandsConfigCLISetErrorsOmitRawArgument(t *testing.T) {
	setUserHome(t, t.TempDir())
	configPath := writeCLISetTestConfig(t)
	const secret = "sk-live-SECRET-1234"

	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "path syntax failure",
			args: []string{"--set", secret},
			want: []string{"set assignment 1", "missing '='"},
		},
		{
			name: "value decode failure at second occurrence",
			args: []string{"--set", "logging.level=warn", "--set", "limits.max_turns=" + secret},
			want: []string{"set assignment 2", "value does not match the config schema"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"--config", configPath}, tt.args...)
			args = append(args, "config")
			_, _, err := executeCLISetCommand(t, args...)
			if err == nil {
				t.Fatal("Execute() error = nil, want a --set parse failure")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want substring %q", err, want)
				}
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("error = %q, must not echo the raw --set argument", err)
			}
		})
	}
}

func TestLoadRuntimeConfigCLISetWiring(t *testing.T) {
	setUserHome(t, t.TempDir())
	t.Setenv(trustProjectConfigEnv, "")
	configPath := writeCLISetTestConfig(t)

	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetErr(&stderr)
	flags := &cliFlags{
		configPath:         configPath,
		model:              "cli",
		verbose:            true,
		logFile:            "/tmp/flag-session.log",
		compactionLogFile:  "/tmp/flag-compaction.log",
		maxTurns:           5,
		trustProjectConfig: true,
		set: []string{
			"models.profiles.default.default_model=test",
			"limits.max_turns=9",
			"logging.level=warn",
			"logging.file=/tmp/set-session.log",
			"logging.compaction_log_file=/tmp/set-compaction.log",
		},
	}

	cfg, err := loadRuntimeConfig(cmd, flags, "")
	if err != nil {
		t.Fatalf("loadRuntimeConfig() error = %v", err)
	}
	if got := cfg.Limits.MaxTurns; got != 9 {
		t.Errorf("limits.max_turns = %d, want 9 from --set", got)
	}
	if got := cfg.Models.Effective.ActiveOrchestratorModel; got != "cli" {
		t.Errorf("active orchestrator model = %q, want cli from --model", got)
	}
	if got := cfg.Logging.Level; got != "debug" {
		t.Errorf("logging.level = %q, want debug from --verbose", got)
	}
	if got := runtimeLogFile(cfg, flags); got != "/tmp/flag-session.log" {
		t.Errorf("runtimeLogFile() = %q, want the --log-file value", got)
	}
	if got := runtimeCompactionLogFile(cfg, flags); got != "/tmp/flag-compaction.log" {
		t.Errorf("runtimeCompactionLogFile() = %q, want the --compaction-log-file value", got)
	}
	if flags.maxTurns != 5 {
		t.Errorf("maxTurns = %d, want the positive --max-turns value 5", flags.maxTurns)
	}
	if !flags.trustResolved || flags.projectTrust != config.ProjectTrustTrusted {
		t.Fatalf("trust resolved = %v, project trust = %v, want the --trust-project-config decision", flags.trustResolved, flags.projectTrust)
	}
	if !strings.Contains(stderr.String(), "--trust-project-config") {
		t.Fatalf("stderr = %q, want the trust flag notice", stderr.String())
	}
}

func TestLoadRuntimeConfigCLISetDoesNotBypassTrust(t *testing.T) {
	home := t.TempDir()
	setUserHome(t, home)
	t.Setenv(trustProjectConfigEnv, "")
	oldInteractive := isInteractiveTerminal
	oldTrustFlow := runTrustFlow
	t.Cleanup(func() {
		isInteractiveTerminal = oldInteractive
		runTrustFlow = oldTrustFlow
	})
	isInteractiveTerminal = func() bool { return false }
	runTrustFlow = func(_ context.Context, _ tui.DialogIO, _ config.ProjectInspection, opts tui.TrustFlowOptions) (tui.TrustChoice, error) {
		if opts.Prompt {
			t.Fatal("non-interactive trust resolution must not show the dialog")
		}
		return tui.TrustDeny, nil
	}

	projectDir := t.TempDir()
	projectConfig := filepath.Join(projectDir, ".steiner", "config.yaml")
	mustMkdirAll(t, filepath.Dir(projectConfig))
	writeFile(t, projectConfig, cliSetTestConfig)
	t.Chdir(projectDir)

	var stderr bytes.Buffer
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetErr(&stderr)
	flags := &cliFlags{set: []string{"limits.max_turns=9"}}

	if _, err := loadRuntimeConfig(cmd, flags, ""); err == nil || !strings.Contains(err.Error(), "is not trusted") {
		t.Fatalf("loadRuntimeConfig() error = %v, want the project trust refusal", err)
	}
	if flags.trustResolved || flags.projectTrust == config.ProjectTrustTrusted {
		t.Fatalf("trust resolved = %v, project trust = %v, want trust unresolved", flags.trustResolved, flags.projectTrust)
	}
	storePath := filepath.Join(home, ".config", "steiner", "trusted_projects.json")
	if _, statErr := os.Stat(storePath); !os.IsNotExist(statErr) {
		t.Fatalf("trust store %s written by refused load: stat error = %v", storePath, statErr)
	}
}

func TestCommandsTools(t *testing.T) {
	oldBuildRuntime := buildRuntime
	t.Cleanup(func() { buildRuntime = oldBuildRuntime })
	var closeCalls atomic.Int32

	buildRuntime = func(_ context.Context, _ *cobra.Command, _ *cliFlags) (cliRuntime, error) {
		return cliRuntime{
			toolNames: []string{"bash", "read", "write"},
			cfg:       testRuntimeConfig("test-model"),
			closeFn: func() error {
				closeCalls.Add(1)
				return nil
			},
		}, nil
	}

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"tools"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got := stdout.String()
	for _, name := range []string{"tools:", "  bash", "  read", "  write"} {
		if !strings.Contains(got, name) {
			t.Fatalf("stdout = %q, want %q", got, name)
		}
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	if got := closeCalls.Load(); got != 1 {
		t.Fatalf("close calls = %d, want 1", got)
	}
}

func TestCommandsSkills(t *testing.T) {
	oldBuildRuntime := buildRuntime
	t.Cleanup(func() { buildRuntime = oldBuildRuntime })
	var closeCalls atomic.Int32

	buildRuntime = func(_ context.Context, _ *cobra.Command, _ *cliFlags) (cliRuntime, error) {
		return cliRuntime{
			skillNames: []string{"review", "debug"},
			cfg:        testRuntimeConfig("test-model"),
			closeFn: func() error {
				closeCalls.Add(1)
				return nil
			},
		}, nil
	}

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"skills"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got := stdout.String()
	for _, name := range []string{"skills:", "  review", "  debug"} {
		if !strings.Contains(got, name) {
			t.Fatalf("stdout = %q, want %q", got, name)
		}
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
	if got := closeCalls.Load(); got != 1 {
		t.Fatalf("close calls = %d, want 1", got)
	}
}

func TestRenderNames(t *testing.T) {
	t.Run("empty names", func(t *testing.T) {
		var buf bytes.Buffer
		stream := output.NewStream(&buf)
		renderNames(stream, "tools", nil)
		got := buf.String()
		if !strings.Contains(got, "no tools configured") {
			t.Fatalf("output = %q, want no tools configured", got)
		}
	})

	t.Run("empty slice", func(t *testing.T) {
		var buf bytes.Buffer
		stream := output.NewStream(&buf)
		renderNames(stream, "skills", []string{})
		got := buf.String()
		if !strings.Contains(got, "no skills configured") {
			t.Fatalf("output = %q, want no skills configured", got)
		}
	})

	t.Run("non-empty names", func(t *testing.T) {
		var buf bytes.Buffer
		stream := output.NewStream(&buf)
		renderNames(stream, "tools", []string{"read", "write"})
		got := buf.String()
		for _, want := range []string{"tools:", "  read", "  write"} {
			if !strings.Contains(got, want) {
				t.Fatalf("output = %q, want %q", got, want)
			}
		}
	})

	t.Run("nil stream", func(_ *testing.T) {
		renderNames(nil, "tools", []string{"bash"})
	})
}

func TestRenderNamesUsesProvidedHeading(t *testing.T) {
	var buf bytes.Buffer
	stream := output.NewStream(&buf)
	renderNames(stream, "custom-heading", []string{"alpha"})
	got := buf.String()
	if !strings.Contains(got, "custom-heading:") {
		t.Fatalf("output = %q, want custom-heading:", got)
	}
	if !strings.Contains(got, "  alpha") {
		t.Fatalf("output = %q, want alpha", got)
	}
}

func TestFormatRelativeTime(t *testing.T) {
	now := time.Now()

	tests := []struct {
		name      string
		timestamp time.Time
		checkFn   func(string) bool
	}{
		{
			name:      "just now (sub-minute)",
			timestamp: now.Add(-30 * time.Second),
			checkFn:   func(s string) bool { return s == "just now" },
		},
		{
			name:      "5 minutes ago",
			timestamp: now.Add(-5 * time.Minute),
			checkFn:   func(s string) bool { return s == "5m ago" },
		},
		{
			name:      "3 hours ago",
			timestamp: now.Add(-3 * time.Hour),
			checkFn:   func(s string) bool { return s == "3h ago" },
		},
		{
			name:      "2 days ago",
			timestamp: now.Add(-2 * 24 * time.Hour),
			checkFn:   func(s string) bool { return s == "2d ago" },
		},
		{
			name:      "6 days ago",
			timestamp: now.Add(-6 * 24 * time.Hour),
			checkFn:   func(s string) bool { return s == "6d ago" },
		},
		{
			name:      "more than 7 days ago uses Jan 2, 2006 format",
			timestamp: now.Add(-30 * 24 * time.Hour),
			checkFn: func(s string) bool {
				// Verify the documented "Jan 2, 2006" format is used.
				longAgo := now.Add(-30 * 24 * time.Hour)
				return s == longAgo.Format("Jan 2, 2006")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := formatRelativeTime(tt.timestamp)
			if !tt.checkFn(got) {
				t.Fatalf("formatRelativeTime(%v) = %q, check failed", tt.timestamp, got)
			}
		})
	}
}

func TestResumeBareListsSessions(t *testing.T) {
	setUserHome(t, t.TempDir())

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--resume"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got, want := stdout.String(), "no sessions\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestResumeWithExecRejected(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{
			name: "equals",
			args: []string{"--resume=some-uuid", "--exec"},
		},
		{
			name: "space separated",
			args: normalizeRootResumeArgsForCommand([]string{"--resume", "some-uuid", "--exec"}, newRootCommand()),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := newRootCommand()
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			cmd.SetArgs(tt.args)

			err := cmd.Execute()
			if err == nil {
				t.Fatal("Execute() error = nil, want error for --resume with --exec")
			}

			errMsg := err.Error()
			if !strings.Contains(errMsg, "unsupported") {
				t.Fatalf("error message = %q, want 'unsupported' in message", errMsg)
			}
		})
	}
}

func TestResumeBareDoesNotConsumeFollowingOption(t *testing.T) {
	setUserHome(t, t.TempDir())

	cmd := newRootCommand()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetArgs(normalizeRootResumeArgsForCommand([]string{"--resume", "--exec", "prompt"}, newRootCommand()))

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if got, want := stdout.String(), "no sessions\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestNormalizeRootResumeArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want []string
	}{
		{
			name: "bare",
			args: []string{"--resume"},
			want: []string{"--resume"},
		},
		{
			name: "equals",
			args: []string{"--resume=session-id"},
			want: []string{"--resume=session-id"},
		},
		{
			name: "space separated",
			args: []string{"--resume", "session-id"},
			want: []string{"--resume=session-id"},
		},
		{
			name: "next option",
			args: []string{"--resume", "--exec", "prompt"},
			want: []string{"--resume", "--exec", "prompt"},
		},
		{
			name: "dash boundary",
			args: []string{"--resume", "--", "prompt"},
			want: []string{"--resume", "--", "prompt"},
		},
		{
			name: "oneshot resume unchanged",
			args: []string{"oneshot", "--resume", "run-id"},
			want: []string{"oneshot", "--resume", "run-id"},
		},
		{
			name: "sandbox launch arguments unchanged",
			args: []string{"sandbox-launch", "--desktop", `WinSta0\steiner`, "--resume", "run-id"},
			want: []string{"sandbox-launch", "--desktop", `WinSta0\steiner`, "--resume", "run-id"},
		},
		{
			name: "sandbox self test arguments unchanged",
			args: []string{"sandbox-selftest", "write", "", "--resume"},
			want: []string{"sandbox-selftest", "write", "", "--resume"},
		},
		{
			name: "root flag value equal to sandbox launch keeps normalizing",
			args: []string{"--log-file", "sandbox-launch", "--resume", "session-id"},
			want: []string{"--log-file", "sandbox-launch", "--resume=session-id"},
		},
		{
			name: "root flag value equal to sandbox self test keeps normalizing",
			args: []string{"--log-file", "sandbox-selftest", "--resume", "session-id"},
			want: []string{"--log-file", "sandbox-selftest", "--resume=session-id"},
		},
		{
			name: "root resume normalized before sandbox launch",
			args: []string{"--resume", "session-id", "sandbox-launch", "--resume", "run-id"},
			want: []string{"--resume=session-id", "sandbox-launch", "--resume", "run-id"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := normalizeRootResumeArgsForCommand(tt.args, newRootCommand()); !slices.Equal(got, tt.want) {
				t.Fatalf("normalizeRootResumeArgsForCommand(%q) = %q, want %q", tt.args, got, tt.want)
			}
		})
	}
}

func TestModelInspectCommand(t *testing.T) {
	tempDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tempDir, "xdg-cache"))
	cache := &metadata.Cache{Dir: metadata.DefaultCacheDir()}
	if err := os.MkdirAll(cache.Dir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(cache.CachePath(), []byte(`{"local":{"models":{"gpt-4o":{"limit":{"context":128000,"output":16384}}}}}`), 0o644); err != nil {
		t.Fatalf("WriteFile(cache) error = %v", err)
	}
	if err := os.WriteFile(cache.MetaPath(), []byte(`{"downloaded_at":"2026-05-01T00:00:00Z","expires_at":"2099-05-20T00:00:00Z","url":"https://models.dev/api.json"}`), 0o644); err != nil {
		t.Fatalf("WriteFile(meta) error = %v", err)
	}
	configPath := filepath.Join(tempDir, "config.yaml")
	writeFile(t, configPath, `providers:
  local:
    type: openai_compat
    base_url: http://localhost:11434/v1
models:
  profiles:
    default:
      default_model: inspect
  definitions:
    inspect:
      provider: local
      id: gpt-4o
      params:
        temperature: 0.2
      extra_params:
        reasoning:
          effort: medium
      prompt_suffix: <|think_off|>
`)

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--config", configPath, "model", "inspect", "inspect"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got := stdout.String()
	for _, want := range []string{
		"alias: inspect",
		"provider: local",
		"backend_id: gpt-4o",
		"limits:",
		"  source: models.dev",
		"  confidence: medium",
		"  context_window: 128000",
		"  max_output_tokens: 16384",
		"derived_policy:",
		"  compaction_threshold: 0.70",
		"  estimator_pad_tokens: 1280",
		"  normal_summary_token_budget: 10240",
		"  emergency_summary_token_budget: 5120",
		"params: {\"temperature\":0.2}",
		"extra_params: {\"reasoning\":{\"effort\":\"medium\"}}",
		"prompt_suffix: \"<|think_off|>\"",
		"tokenizer:",
		"  strategy: tiktoken",
		"  confidence: high",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
	}
	for _, absent := range []string{
		"safety_margin_tokens",
		"summary_max_tokens",
		"output_reserve",
	} {
		if strings.Contains(got, absent) {
			t.Fatalf("stdout = %q, want %q absent", got, absent)
		}
	}
	if !strings.Contains(stderr.String(), trustProjectConfigEnv) {
		t.Fatalf("stderr = %q, want project trust notice", stderr.String())
	}

	// --set reaches the model inspect config load path as well.
	stdout.Reset()
	stderr.Reset()
	cmd = newRootCommand()
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{
		"--config", configPath,
		"--set", `models.definitions.inspect.prompt_suffix="<|set|>"`,
		"model", "inspect", "inspect",
	})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() with --set error = %v", err)
	}
	if got := stdout.String(); !strings.Contains(got, `prompt_suffix: "<|set|>"`) {
		t.Fatalf("stdout = %q, want the --set prompt_suffix", got)
	}
}

func TestModelMetadataStatusCommand(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)

	cache := runtimeMetadataCache(nil)
	if err := os.MkdirAll(cache.Dir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(cache.CachePath(), []byte(`{"openai":{"models":{"gpt-4o":{},"gpt-4.1":{}}}}`), 0o644); err != nil {
		t.Fatalf("WriteFile(cache) error = %v", err)
	}
	metaData, err := json.Marshal(metadata.CacheMetadata{
		DownloadedAt: time.Now().Add(-2 * time.Hour),
		ExpiresAt:    time.Now().Add(2 * time.Hour),
		URL:          "https://models.dev/api.json",
	})
	if err != nil {
		t.Fatalf("Marshal(meta) error = %v", err)
	}
	if err := os.WriteFile(cache.MetaPath(), metaData, 0o644); err != nil {
		t.Fatalf("WriteFile(meta) error = %v", err)
	}

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"model-metadata", "status"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}

	got := stdout.String()
	for _, want := range []string{
		"cache_path: " + cache.CachePath(),
		"size_bytes: ",
		"age: ",
		"freshness: fresh",
		"model_count: 2",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestModelMetadataStatusReportsLoadError(t *testing.T) {
	cache := &metadata.Cache{Dir: t.TempDir()}
	if err := os.MkdirAll(cache.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(cache.CachePath(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache.MetaPath(), []byte(`{"url":"https://models.dev/api.json"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cache.CachePath(), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cache.CachePath(), 0o600) })
	var out bytes.Buffer
	if err := printMetadataStatus(&out, cache); err == nil || !strings.Contains(err.Error(), "load cache data") {
		t.Fatalf("printMetadataStatus() error = %v, want load cache data error", err)
	}
}

func TestModelMetadataClearCommand(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)

	cache := runtimeMetadataCache(nil)
	if err := os.MkdirAll(cache.Dir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(cache.CachePath(), []byte(`{}`), 0o644); err != nil {
		t.Fatalf("WriteFile(cache) error = %v", err)
	}
	if err := os.WriteFile(cache.MetaPath(), []byte(`{"url":"https://models.dev/api.json"}`), 0o644); err != nil {
		t.Fatalf("WriteFile(meta) error = %v", err)
	}

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"model-metadata", "clear"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(stdout.String(), "model metadata cache cleared") {
		t.Fatalf("stdout = %q, want clear confirmation", stdout.String())
	}
	if _, err := os.Stat(cache.CachePath()); !os.IsNotExist(err) {
		t.Fatalf("cache file still exists, stat err = %v", err)
	}
	if _, err := os.Stat(cache.MetaPath()); !os.IsNotExist(err) {
		t.Fatalf("meta file still exists, stat err = %v", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", stderr.String())
	}
}

func TestModelMetadataRefreshCommand(t *testing.T) {
	oldFactory := metadataCacheFactory
	t.Cleanup(func() { metadataCacheFactory = oldFactory })

	payload := []byte(`{"models":{"gpt-4o":{"context":128000,"maxOutputTokens":16384}}}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	cache := &metadata.Cache{
		Dir: t.TempDir(),
		HTTPClient: &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				req.URL.Scheme = "http"
				req.URL.Host = strings.TrimPrefix(server.URL, "http://")
				return http.DefaultTransport.RoundTrip(req)
			}),
		},
	}
	metadataCacheFactory = func(_ *http.Client) *metadata.Cache { return cache }

	cmd := newRootCommand()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"model-metadata", "refresh"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(stdout.String(), "model metadata cache refreshed") {
		t.Fatalf("stdout = %q, want refresh confirmation", stdout.String())
	}
	data, err := os.ReadFile(cache.CachePath())
	if err != nil {
		t.Fatalf("ReadFile(cache) error = %v", err)
	}
	if string(data) != string(payload) {
		t.Fatalf("cache data = %q, want %q", string(data), string(payload))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}
