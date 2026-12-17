package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/tui"
)

func newTrustTestCommand(stderr *bytes.Buffer) *cobra.Command {
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.SetErr(stderr)
	return cmd
}

func withProjectTrustSeams(t *testing.T) {
	t.Helper()
	// TestMain sets this globally so unrelated tests don't hit the trust
	// prompt; clear it here so these tests exercise the real precedence.
	t.Setenv(trustProjectConfigEnv, "")
	oldInteractive := isInteractiveTerminal
	oldTrustFlow := runTrustFlow
	oldInspect := inspectProject
	oldTrust := trustProject
	oldNow := nowFunc
	t.Cleanup(func() {
		isInteractiveTerminal = oldInteractive
		runTrustFlow = oldTrustFlow
		inspectProject = oldInspect
		trustProject = oldTrust
		nowFunc = oldNow
	})
}

// stubTrustFlow replaces the trust flow seam with a fixed choice and records
// the options it received.
func stubTrustFlow(t *testing.T, choice tui.TrustChoice, got *tui.TrustFlowOptions) {
	t.Helper()
	runTrustFlow = func(_ context.Context, _ tui.DialogIO, _ config.ProjectInspection, opts tui.TrustFlowOptions) (tui.TrustChoice, error) {
		*got = opts
		return choice, nil
	}
}

// errWriteFailed is returned by errorWriter so tests can assert write-error wrapping.
var errWriteFailed = errors.New("write failed")

// errorWriter fails every write so checked write paths can be tested.
type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errWriteFailed }

func TestEnsureProjectTrust(t *testing.T) {
	t.Run("stored trusted", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj", Trusted: true}, nil
		}
		var gotOpts tui.TrustFlowOptions
		stubTrustFlow(t, tui.TrustDeny, &gotOpts)
		trustProject = func(config.LoadOptions, string, time.Time) error {
			t.Fatal("trustProject must not be called for stored trust")
			return nil
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("ensureProjectTrust() error = %v", err)
		}
		if flags.projectTrust != config.ProjectTrustTrusted {
			t.Fatalf("projectTrust = %v, want trusted", flags.projectTrust)
		}
		if flags.trustSource != config.TrustSourceStored {
			t.Fatalf("trustSource = %q, want stored", flags.trustSource)
		}
		if gotOpts.Prompt {
			t.Fatalf("flow options = %+v, want no prompt for stored trust", gotOpts)
		}
	})

	t.Run("trust flag", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		trustProject = func(config.LoadOptions, string, time.Time) error {
			t.Fatal("trustProject must not be called for the flag path")
			return nil
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{trustProjectConfig: true}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("ensureProjectTrust() error = %v", err)
		}
		if flags.trustSource != "flag" {
			t.Fatalf("trustSource = %q, want flag", flags.trustSource)
		}
		if !strings.Contains(stderr.String(), "--trust-project-config") {
			t.Fatalf("stderr = %q, want mention of --trust-project-config", stderr.String())
		}
	})

	t.Run("trust env true and TRUE", func(t *testing.T) {
		for _, val := range []string{"1", "TRUE"} {
			withProjectTrustSeams(t)
			isInteractiveTerminal = func() bool { return false }
			inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
				return config.ProjectInspection{ProjectRoot: "/proj"}, nil
			}
			trustProject = func(config.LoadOptions, string, time.Time) error {
				t.Fatal("trustProject must not be called for the env path")
				return nil
			}
			t.Setenv(trustProjectConfigEnv, val)

			var stderr bytes.Buffer
			cmd := newTrustTestCommand(&stderr)
			flags := &cliFlags{}
			if err := ensureProjectTrust(cmd, flags); err != nil {
				t.Fatalf("ensureProjectTrust() error = %v", err)
			}
			if flags.trustSource != "env" {
				t.Fatalf("val %q: trustSource = %q, want env", val, flags.trustSource)
			}
		}
	})

	t.Run("trust env 0 falls through to non-interactive error", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		t.Setenv(trustProjectConfigEnv, "0")

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		err := ensureProjectTrust(cmd, flags)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), "--trust-project-config") || !strings.Contains(err.Error(), trustProjectConfigEnv) {
			t.Fatalf("error = %v, want mention of both escape hatches", err)
		}
	})

	t.Run("interactive trust always persists", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return true }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		var trustedRoot string
		trustProject = func(_ config.LoadOptions, root string, _ time.Time) error {
			trustedRoot = root
			return nil
		}
		var gotOpts tui.TrustFlowOptions
		stubTrustFlow(t, tui.TrustAlways, &gotOpts)

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("ensureProjectTrust() error = %v", err)
		}
		if trustedRoot != "/proj" {
			t.Fatalf("trustProject called with root = %q, want /proj", trustedRoot)
		}
		if flags.trustSource != config.TrustSourceAlways {
			t.Fatalf("trustSource = %q, want always", flags.trustSource)
		}
		if !gotOpts.Interactive || !gotOpts.Prompt {
			t.Fatalf("flow options = %+v, want interactive prompt", gotOpts)
		}
	})

	t.Run("interactive trust session does not persist", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return true }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		trustProject = func(config.LoadOptions, string, time.Time) error {
			t.Fatal("trustProject must not be called for a session trust")
			return nil
		}
		var gotOpts tui.TrustFlowOptions
		stubTrustFlow(t, tui.TrustSession, &gotOpts)

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("ensureProjectTrust() error = %v", err)
		}
		if flags.trustSource != config.TrustSourceSession {
			t.Fatalf("trustSource = %q, want session", flags.trustSource)
		}
		if !gotOpts.Prompt {
			t.Fatalf("flow options = %+v, want prompt", gotOpts)
		}
	})

	t.Run("unknown trust choice fails closed without persisting", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return true }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		trustProject = func(config.LoadOptions, string, time.Time) error {
			t.Fatal("trustProject must not be called for an unrecognised trust choice")
			return nil
		}
		var gotOpts tui.TrustFlowOptions
		stubTrustFlow(t, tui.TrustChoice(-1), &gotOpts)

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		err := ensureProjectTrust(cmd, flags)
		if err == nil || !strings.Contains(err.Error(), "project not trusted:") {
			t.Fatalf("error = %v, want project not trusted", err)
		}
		if flags.trustResolved {
			t.Fatal("trustResolved = true after an unrecognised trust choice")
		}
		if flags.trustSource != "" {
			t.Fatalf("trustSource = %q, want empty after an unrecognised trust choice", flags.trustSource)
		}
		if !gotOpts.Prompt {
			t.Fatalf("flow options = %+v, want prompt", gotOpts)
		}
	})

	t.Run("interactive trust deny errors", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return true }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		var gotOpts tui.TrustFlowOptions
		stubTrustFlow(t, tui.TrustDeny, &gotOpts)

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		err := ensureProjectTrust(cmd, flags)
		if err == nil || !strings.Contains(err.Error(), "project not trusted:") {
			t.Fatalf("error = %v, want project not trusted", err)
		}
		if !gotOpts.Prompt {
			t.Fatalf("flow options = %+v, want prompt", gotOpts)
		}
	})

	t.Run("non-interactive with no flag env or stored trust errors", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		err := ensureProjectTrust(cmd, flags)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), "--trust-project-config") || !strings.Contains(err.Error(), trustProjectConfigEnv) {
			t.Fatalf("error = %v, want mention of both escape hatches", err)
		}
	})

	t.Run("exec flag forces non-interactive even on a tty", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return true }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		var gotOpts tui.TrustFlowOptions
		stubTrustFlow(t, tui.TrustDeny, &gotOpts)

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{exec: true}
		err := ensureProjectTrust(cmd, flags)
		if err == nil || !strings.Contains(err.Error(), "--trust-project-config") {
			t.Fatalf("error = %v, want non-interactive error", err)
		}
		if gotOpts.Interactive || gotOpts.Prompt {
			t.Fatalf("flow options = %+v, want non-interactive without prompt", gotOpts)
		}
	})

	t.Run("dialog uses terminal streams while the notice keeps the command stderr", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return true }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		var gotDIO tui.DialogIO
		var gotOpts tui.TrustFlowOptions
		runTrustFlow = func(_ context.Context, dio tui.DialogIO, _ config.ProjectInspection, opts tui.TrustFlowOptions) (tui.TrustChoice, error) {
			gotDIO = dio
			gotOpts = opts
			return tui.TrustSession, nil
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("ensureProjectTrust() error = %v", err)
		}
		if gotDIO.In != os.Stdin {
			t.Fatalf("dialog input = %T, want os.Stdin", gotDIO.In)
		}
		if gotDIO.Out != os.Stderr {
			t.Fatalf("dialog output = %T, want os.Stderr", gotDIO.Out)
		}
		if gotOpts.NoticeOut != cmd.ErrOrStderr() {
			t.Fatalf("notice writer = %T, want the command stderr writer", gotOpts.NoticeOut)
		}
	})

	t.Run("store notice reaches the flow alongside the prompt", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return true }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}, nil
		}
		var gotInsp config.ProjectInspection
		var gotOpts tui.TrustFlowOptions
		runTrustFlow = func(_ context.Context, _ tui.DialogIO, insp config.ProjectInspection, opts tui.TrustFlowOptions) (tui.TrustChoice, error) {
			gotInsp = insp
			gotOpts = opts
			return tui.TrustSession, nil
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("ensureProjectTrust() error = %v", err)
		}
		if gotInsp.StoreNotice != "trust store was corrupt and reset" {
			t.Fatalf("flow inspection StoreNotice = %q, want the store notice", gotInsp.StoreNotice)
		}
		if !gotOpts.Interactive || !gotOpts.Prompt {
			t.Fatalf("flow options = %+v, want interactive prompt", gotOpts)
		}
	})

	t.Run("flow error precedes the untrusted-project error", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}, nil
		}
		wantErr := errors.New("notice boom")
		runTrustFlow = func(context.Context, tui.DialogIO, config.ProjectInspection, tui.TrustFlowOptions) (tui.TrustChoice, error) {
			return tui.TrustDeny, wantErr
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want the flow error %v", err, wantErr)
		}
	})

	t.Run("store notice non-interactive printed to stderr without a dialog", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj", Trusted: true, StoreNotice: "trust store was corrupt and reset"}, nil
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("ensureProjectTrust() error = %v", err)
		}
		if !strings.Contains(stderr.String(), "trust store was corrupt and reset") {
			t.Fatalf("stderr = %q, want the store notice", stderr.String())
		}
	})

	t.Run("store notice non-interactive precedes the untrusted error", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}, nil
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		err := ensureProjectTrust(cmd, flags)
		if err == nil || !strings.Contains(err.Error(), "--trust-project-config") {
			t.Fatalf("error = %v, want the untrusted-project error", err)
		}
		if !strings.Contains(stderr.String(), "trust store was corrupt and reset") {
			t.Fatalf("stderr = %q, want the store notice before the error", stderr.String())
		}
	})

	t.Run("flag notice write failure is reported", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{ProjectRoot: "/proj"}, nil
		}
		trustProject = func(config.LoadOptions, string, time.Time) error {
			t.Fatal("trustProject must not be called for the flag path")
			return nil
		}

		cmd := &cobra.Command{}
		cmd.SetContext(context.Background())
		cmd.SetErr(errorWriter{})
		flags := &cliFlags{trustProjectConfig: true}
		err := ensureProjectTrust(cmd, flags)
		if err == nil || !strings.Contains(err.Error(), "write trust notice") {
			t.Fatalf("error = %v, want a trust notice write error", err)
		}
		if flags.trustResolved {
			t.Fatal("trustResolved = true after a notice write failure")
		}
	})

	t.Run("memoised: inspectProject called once across two invocations", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		calls := 0
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			calls++
			return config.ProjectInspection{ProjectRoot: "/proj", Trusted: true}, nil
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("first ensureProjectTrust() error = %v", err)
		}
		if err := ensureProjectTrust(cmd, flags); err != nil {
			t.Fatalf("second ensureProjectTrust() error = %v", err)
		}
		if calls != 1 {
			t.Fatalf("inspectProject called %d times, want 1", calls)
		}
	})

	t.Run("inspect error is propagated", func(t *testing.T) {
		withProjectTrustSeams(t)
		isInteractiveTerminal = func() bool { return false }
		wantErr := errors.New("boom")
		inspectProject = func(config.LoadOptions) (config.ProjectInspection, error) {
			return config.ProjectInspection{}, wantErr
		}

		var stderr bytes.Buffer
		cmd := newTrustTestCommand(&stderr)
		flags := &cliFlags{}
		if err := ensureProjectTrust(cmd, flags); err == nil || !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want wrapping %v", err, wantErr)
		}
	})
}
