package main

import (
	"errors"
	"os"
	"runtime"
	"strings"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/provider"
)

var version = "dev"
var commit = "none"

// dirty is set by the build (-X main.dirty) to "true" when the working tree
// had uncommitted changes. It is a string because -X can only set strings;
// buildDirty() converts it.
var dirty = ""
var buildDate = "unknown"
var goVersion = runtime.Version()

var newOpenAICompat = func(cfg provider.ClientConfig) (provider.Provider, error) {
	return provider.NewOpenAICompat(cfg)
}
var newAnthropic = func(cfg provider.ClientConfig) (provider.Provider, error) {
	return provider.NewAnthropic(cfg)
}
var newCodexResponses = func(cfg provider.ClientConfig) (provider.Provider, error) {
	return provider.NewCodexResponses(cfg)
}

func main() {
	if err := executeRootCommand(os.Args[1:]); err != nil {
		os.Exit(exitStatus(err))
	}
}

// exitCodeError carries the process status a command needs instead of the
// default failure status.
type exitCodeError struct {
	code int
	err  error
}

func (e *exitCodeError) Error() string { return e.err.Error() }
func (e *exitCodeError) Unwrap() error { return e.err }
func (e *exitCodeError) ExitCode() int { return e.code }

// exitStatus maps a root command error to a process status: the status the
// error carries when it has one, otherwise the default failure status.
func exitStatus(err error) int {
	var coded interface{ ExitCode() int }
	if errors.As(err, &coded) {
		return coded.ExitCode()
	}
	return 1
}

func executeRootCommand(args []string) error {
	cmd := newRootCommand()
	cmd.SetArgs(normalizeRootResumeArgsForCommand(args, cmd))
	return cmd.Execute()
}

func normalizeRootResumeArgsForCommand(args []string, cmd *cobra.Command) []string {
	normalized := make([]string, 0, len(args))
	// pendingValue marks a root flag whose value is the next token. A value
	// token never arms pendingValue and never opens a new --set payload, so a
	// literal --set used as a value is not mistaken for the option itself.
	pendingValue := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		// oneshot and the sandbox helpers parse their own arguments, so a
		// --resume after them belongs to the subcommand. A helper name consumed
		// as a root flag's value is a value, not a command boundary.
		if arg == "--" || arg == "oneshot" || (!pendingValue && (arg == sandboxLaunchCommandName || arg == sandboxSelfTestCommandName)) {
			normalized = append(normalized, args[i:]...)
			break
		}
		if arg == "--resume" && i+1 < len(args) && args[i+1] != "--" && !strings.HasPrefix(args[i+1], "-") {
			normalized = append(normalized, "--resume="+args[i+1])
			i++
			pendingValue = false
			continue
		}
		if arg == "--set" && !pendingValue {
			// Keep the payload as one argument unit so it is never read as a
			// flag or command name.
			normalized = append(normalized, arg)
			if i+1 < len(args) {
				normalized = append(normalized, args[i+1])
				i++
			}
			continue
		}
		// A token consumed as another flag's value is not a flag itself, so it
		// must not arm pendingValue for the token that follows it.
		pendingValue = !pendingValue && rootFlagTakesSeparateValue(cmd, arg)
		normalized = append(normalized, arg)
	}
	return normalized
}

// rootFlagTakesSeparateValue reports whether arg is a root flag that consumes
// the following token, such as --log-file.
func rootFlagTakesSeparateValue(cmd *cobra.Command, arg string) bool {
	if !strings.HasPrefix(arg, "--") || strings.Contains(arg, "=") {
		return false
	}
	flag := cmd.Flag(strings.TrimPrefix(arg, "--"))
	return flag != nil && flag.NoOptDefVal == ""
}
