package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/acp"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/skill"
	"github.com/luispabon/steiner/skills"
)

// newACPCommand returns the stdio-only Agent Client Protocol server command.
func newACPCommand(flags *cliFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "acp",
		Short: "Serve the Agent Client Protocol over stdio",
		Long:  "Serve the Agent Client Protocol (ACP) on stdio. Standard output carries protocol messages only; diagnostics go to standard error or the configured log file.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runACPCommand(cmd, flags)
		},
	}
}

func runACPCommand(cmd *cobra.Command, flags *cliFlags) (err error) {
	baseFlags := cloneACPCliFlags(flags)

	logger, closeLogger, err := configureACPLogger(cmd.ErrOrStderr(), &baseFlags)
	if err != nil {
		return err
	}
	defer func() {
		if closeLogger != nil {
			// Best effort: the protocol exchange is already over.
			_ = closeLogger()
		}
	}()
	// Registered after the logger close, so the panic is logged before the log file closes.
	defer func() {
		if r := recover(); r != nil {
			logger.Error("acp: panic", "panic", r, "stack", string(debug.Stack()))
			err = fmt.Errorf("acp: panic: %v", r)
		}
	}()

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("get home dir: %w", err)
	}
	store, err := session.NewStore(filepath.Join(homeDir, ".config", "steiner", "sessions"))
	if err != nil {
		return fmt.Errorf("load session store: %w", err)
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := acp.NewServer(acp.ServerOptions{
		Factory: &acpSessionFactory{
			flags:           &baseFlags,
			mcpNoticeWriter: &lockedWriter{w: cmd.ErrOrStderr()},
		},
		Store:            store,
		LoadConfig:       acpConfigLoader(cmd, &baseFlags),
		LoadSkills:       acpLoadSkills,
		CodexLogin:       acpCodexLogin(cmd.ErrOrStderr()),
		Version:          version,
		ConfigPath:       baseFlags.configPath,
		Logger:           logger,
		TrustProcessWide: acpTrustProcessWide(&baseFlags),
	})
	err = acpServeRunner(ctx, srv, cmd.InOrStdin(), cmd.OutOrStdout())
	if err != nil && errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}

// acpServeRunner runs the ACP protocol loop for runACPCommand. Tests replace it
// to panic on the command goroutine without a live peer.
var acpServeRunner = func(ctx context.Context, srv *acp.Server, in io.Reader, out io.Writer) error {
	return srv.Serve(ctx, in, out)
}

// configureACPLogger installs the single process-wide slog handler. The ACP
// stream never carries logs, so diagnostics go to stderr or, when --log-file is
// set, the sibling slog file shared with session logging.
func configureACPLogger(stderr io.Writer, flags *cliFlags) (*slog.Logger, func() error, error) {
	w := stderr
	var closer func() error
	if logFile := strings.TrimSpace(flags.logFile); logFile != "" {
		fileWriter, closeFile, err := runtimeSlogWriter(logFile)
		if err != nil {
			return nil, nil, err
		}
		w, closer = fileWriter, closeFile
	}
	level := "info"
	if flags.verbose {
		level = "debug"
	}
	output.ConfigureLogger(w, level)
	return slog.Default(), closer, nil
}

// acpLoadSkills discovers the invocable skills for an ACP session root using
// the same roots and bundled skill set as the headless host. The config
// argument is required by the ServerOptions.LoadSkills shape; discovery needs
// only the root and bundled skills.
func acpLoadSkills(ctx context.Context, root string, _ config.Config) ([]acp.SkillInfo, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		// Missing home only drops user skill roots; project and bundled skills still load.
		homeDir = ""
	}
	loaded, err := skill.Loader{
		RootDirs:  prompt.SkillRoots(homeDir, root),
		BundledFS: skills.FS,
	}.Discover(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]acp.SkillInfo, 0, len(loaded))
	for _, loadedSkill := range loaded {
		out = append(out, acp.SkillInfo{Name: loadedSkill.Name, Description: loadedSkill.Summary})
	}
	return out, nil
}

// acpCodexLoginRunner runs the Codex browser sign-in flow. Tests replace it to
// observe the output writer without starting a browser.
var acpCodexLoginRunner = runCodexLogin

// acpCodexLogin returns the authenticate runner for the Codex ChatGPT method.
// Browser-flow output goes to stderr; stdout carries protocol messages only.
func acpCodexLogin(stderr io.Writer) func(context.Context) error {
	out := &lockedWriter{w: stderr}
	return func(ctx context.Context) error {
		return acpCodexLoginRunner(ctx, out, codexLoginOptions{})
	}
}

// acpTrustProcessWide honors the CLI project-trust escape hatches for the whole
// ACP process.
func acpTrustProcessWide(flags *cliFlags) bool {
	return flags.trustProjectConfig || config.EnvTruthy(os.Getenv(trustProjectConfigEnv))
}

// acpConfigLoader loads configuration anchored at root with the trust decision
// the ACP server resolved for that session.
func acpConfigLoader(cmd *cobra.Command, flags *cliFlags) func(root string, trust config.ProjectTrust) (config.Config, error) {
	return func(root string, trust config.ProjectTrust) (config.Config, error) {
		trustPtr := trust
		return loadCLIConfigWithTrustOverride(cmd, flags, runtimeConfigOverrides(flags, ""), &trustPtr, root)
	}
}

func cloneACPCliFlags(flags *cliFlags) cliFlags {
	if flags == nil {
		return cliFlags{}
	}
	copied := *flags
	copied.set = append([]string(nil), flags.set...)
	return copied
}

// lockedWriter serialises writes to a destination that is not safe for
// concurrent use, such as a Cobra-supplied buffer shared across session builds.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// acpSessionFactory adapts an ACP session spec into a headless steiner host.
type acpSessionFactory struct {
	flags *cliFlags
	// mcpNoticeWriter carries the name-only MCP collision notice to the process
	// stderr; the headless host discards its own command stderr.
	mcpNoticeWriter io.Writer
}

var _ acp.SessionFactory = (*acpSessionFactory)(nil)

func (f *acpSessionFactory) Build(ctx context.Context, spec acp.SessionSpec) (acp.SessionHost, error) {
	flags := cloneACPCliFlags(f.flags)
	host, err := buildSessionHost(ctx, &flags, acpRuntimeOptionsForSession(spec, f.mcpNoticeWriter))
	if err != nil {
		return nil, err
	}
	return host, nil
}

func acpRuntimeOptionsForSession(spec acp.SessionSpec, mcpNoticeWriter io.Writer) runtimeOptions {
	trust := spec.ConfigTrust
	return runtimeOptions{
		ProjectRoot:           spec.ProjectRoot,
		WorkDir:               spec.ProjectRoot,
		ExtraRoots:            spec.ExtraRoots,
		ExtraMCPServers:       spec.MCPServers,
		MCPNoticeWriter:       mcpNoticeWriter,
		ConfigTrust:           &trust,
		ToolEnvOptions:        spec.ToolEnvOptions,
		Events:                spec.Events,
		HandleRunSignals:      false,
		ConfigureGlobalLogger: false,
		NoteGlobalResume:      false,
		ThreadID:              spec.ThreadID,
		ResumeSessionID:       spec.ResumeSessionID,
	}
}
