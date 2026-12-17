package main

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tui"
)

// trustProjectConfigEnv mirrors the policy's escape-hatch name for the CLI's
// flag and notice text.
const trustProjectConfigEnv = config.TrustProjectConfigEnv

// Test seams, mirroring the buildRuntime seam pattern in runtime.go.
var (
	isInteractiveTerminal = func() bool {
		return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stderr.Fd())
	}
	runTrustFlow   = tui.RunTrustFlow
	inspectProject = config.InspectProject
	trustProject   = config.TrustProject
	nowFunc        = time.Now
)

// dialogWarning is a non-fatal standalone-dialog fallback diagnostic buffered
// while the trust flow runs.
type dialogWarning struct {
	message string
	err     error
}

// emitDialogWarnings writes buffered dialog fallback diagnostics through slog.
func emitDialogWarnings(warnings []dialogWarning) {
	for _, warning := range warnings {
		slog.Warn(warning.message, "error", warning.err)
	}
}

// flushDialogWarnings emits warnings deferred during buildRuntimeCore and clears
// the buffer so a later flush does not log them twice.
func flushDialogWarnings(flags *cliFlags) {
	if len(flags.dialogWarnings) == 0 {
		return
	}
	warnings := flags.dialogWarnings
	flags.dialogWarnings = nil
	emitDialogWarnings(warnings)
}

// ensureProjectTrust resolves project config trust exactly once per process,
// in order: already-resolved (memoised) → stored trust → --trust-project-config
// flag → STEINER_TRUST_PROJECT_CONFIG env → interactive trust dialog → hard
// error. The config policy decides the source and internal/tui presents the
// notice and dialog; this adapter owns persistence and flag wiring.
func ensureProjectTrust(cmd *cobra.Command, flags *cliFlags) error {
	if flags.trustResolved {
		return nil
	}

	opts := config.LoadOptions{CLI: config.CLIOverrides{ConfigPath: flags.configPath}}
	insp, err := inspectProject(opts)
	if err != nil {
		return fmt.Errorf("inspect project config: %w", err)
	}

	interactive := !flags.exec && isInteractiveTerminal()
	decision, resolveErr := config.ResolveTrustDecision(insp, config.TrustResolutionOptions{
		TrustFlag:   flags.trustProjectConfig,
		EnvValue:    os.Getenv(trustProjectConfigEnv),
		Interactive: interactive,
	})

	// The flow runs before the resolution error is returned so a trust store
	// notice still reaches the user ahead of the untrusted-project error. The
	// dialog owns the real terminal streams even on commands whose stderr writer
	// is io.Discard, so the plain notice is routed to cmd.ErrOrStderr separately.
	// Dialog fallback warnings are buffered while the dialog owns the terminal.
	// Runtime builds defer slog emission until buildRuntimeCore has configured
	// the logger; other commands emit immediately after runTrustFlow returns.
	var warnings []dialogWarning
	dio := tui.DialogIO{
		In:  os.Stdin,
		Out: os.Stderr,
		Warn: func(message string, err error) {
			warnings = append(warnings, dialogWarning{message: message, err: err})
		},
	}
	choice, err := runTrustFlow(cmd.Context(), dio, insp, tui.TrustFlowOptions{
		Interactive: interactive,
		Prompt:      decision.NeedsDialog,
		NoticeOut:   cmd.ErrOrStderr(),
	})
	// The dialog program has exited and restored the terminal, so report the
	// buffered warnings before any flow or resolution error returns.
	if flags.deferTrustWarnings {
		flags.dialogWarnings = append(flags.dialogWarnings, warnings...)
	} else {
		emitDialogWarnings(warnings)
	}
	if err != nil {
		return err
	}
	if resolveErr != nil {
		return resolveErr
	}

	if decision.NeedsDialog {
		if decision, err = trustDecisionFromChoice(insp, choice); err != nil {
			return err
		}
	}
	if decision.Persist {
		if err := trustProject(opts, insp.ProjectRoot, nowFunc()); err != nil {
			return fmt.Errorf("trust project: %w", err)
		}
	}
	if err := announceTrustSource(cmd.ErrOrStderr(), insp.ProjectRoot, decision.Source); err != nil {
		return err
	}

	flags.projectTrust = config.ProjectTrustTrusted
	flags.trustSource = decision.Source
	flags.projectRoot = insp.ProjectRoot
	flags.trustResolved = true
	return nil
}

// trustDecisionFromChoice maps a trust dialog answer to a decision. TrustDeny,
// and any unrecognised choice, is reported as an error before any persistence.
func trustDecisionFromChoice(insp config.ProjectInspection, choice tui.TrustChoice) (config.TrustDecision, error) {
	switch choice {
	case tui.TrustAlways:
		return config.TrustDecision{Source: config.TrustSourceAlways, Persist: true}, nil
	case tui.TrustSession:
		return config.TrustDecision{Source: config.TrustSourceSession}, nil
	default:
		return config.TrustDecision{}, fmt.Errorf("project not trusted: %s", insp.ProjectRoot)
	}
}

// announceTrustSource writes the stderr notice for trust granted without a
// dialog. Stored, dialog and session decisions are silent.
func announceTrustSource(w io.Writer, projectRoot, source string) error {
	switch source {
	case config.TrustSourceFlag:
		if _, err := fmt.Fprintf(w, "trusting project %s for this run (--trust-project-config)\n", projectRoot); err != nil {
			return fmt.Errorf("write trust notice: %w", err)
		}
	case config.TrustSourceEnv:
		if _, err := fmt.Fprintf(w, "trusting project %s for this run (%s=1)\n", projectRoot, trustProjectConfigEnv); err != nil {
			return fmt.Errorf("write trust notice: %w", err)
		}
	}
	return nil
}

// loadCLIConfig resolves project trust (once per process) and loads config.
func loadCLIConfig(cmd *cobra.Command, flags *cliFlags, cli config.CLIOverrides) (config.Config, error) {
	if err := ensureProjectTrust(cmd, flags); err != nil {
		return config.Config{}, err
	}
	// The raw --set assignments live only on flags, so take them here and keep
	// every resolved-trust load path on the same override source.
	cli.Set = flags.set
	return config.Load(config.LoadOptions{CLI: cli, ProjectTrust: flags.projectTrust})
}

// loadCLIConfigWithTrustOverride loads config with an explicit project trust
// decision when trust is non-nil: ensureProjectTrust is skipped, so there is no
// memoized flag update, trust-store read, or dialog. workingDir anchors the
// project config layer for a runtime rooted outside the process working
// directory. A nil trust keeps the legacy loadCLIConfig path unchanged.
func loadCLIConfigWithTrustOverride(cmd *cobra.Command, flags *cliFlags, cli config.CLIOverrides, trust *config.ProjectTrust, workingDir string) (config.Config, error) {
	if trust == nil {
		return loadCLIConfig(cmd, flags, cli)
	}
	cli.Set = flags.set
	opts := config.LoadOptions{CLI: cli, ProjectTrust: *trust, WorkingDir: workingDir}
	return config.Load(opts)
}
