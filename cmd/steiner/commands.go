package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/session"
)

const resumeListValue = "__list_sessions__"

func newRootCommand() *cobra.Command {
	flags := &cliFlags{}

	rootCmd := &cobra.Command{
		Use:          "steiner",
		Version:      version,
		SilenceUsage: true,
		Args:         cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if flags.resume == resumeListValue {
				flags.resume = ""
			}
			if flags.resume != "" && flags.resume != strings.TrimSpace(flags.resume) {
				flags.resume = strings.TrimSpace(flags.resume)
			}
			resumeSet := cmd.Flags().Changed("resume")
			if resumeSet && flags.resume == "" {
				return runListSessions(cmd, flags)
			}
			if resumeSet && flags.resume != "" {
				if flags.exec {
					return fmt.Errorf("--resume unsupported with --exec mode")
				}
				return runInteractiveMode(cmd, flags)
			}
			if flags.exec {
				return runExecMode(cmd, flags, args)
			}
			if len(args) > 0 {
				return fmt.Errorf("unexpected arguments: %s", strings.Join(args, " "))
			}
			return runInteractiveMode(cmd, flags)
		},
	}

	rootCmd.PersistentFlags().StringVar(&flags.configPath, "config", "", "project config file path")
	rootCmd.PersistentFlags().StringVar(&flags.model, "model", "", "override selected model alias")
	rootCmd.PersistentFlags().StringVar(&flags.profile, "profile", "", "select model profile")
	rootCmd.PersistentFlags().StringArrayVar(&flags.set, "set", nil, "override a config value with PATH=YAML_VALUE (repeatable)")
	rootCmd.PersistentFlags().BoolVar(&flags.verbose, "verbose", false, "enable verbose logging")
	rootCmd.PersistentFlags().BoolVar(&flags.exec, "exec", false, "run a single request and exit")
	rootCmd.PersistentFlags().StringVar(&flags.logFile, "log-file", "", "write full session logs to file")
	rootCmd.PersistentFlags().StringVar(&flags.compactionLogFile, "compaction-log-file", "", "write compaction logs to file")
	rootCmd.PersistentFlags().IntVar(&flags.maxTurns, "max-turns", 0, "maximum agent turns for --exec mode (0 uses config default)")
	rootCmd.PersistentFlags().BoolVar(&flags.enableStreaming, "enable-streaming", false, "enable streaming responses in --exec mode (default: non-streaming)")
	rootCmd.PersistentFlags().BoolVar(&flags.unsafe, "unsafe", false, "disable the tool sandbox")
	rootCmd.PersistentFlags().BoolVar(&flags.dev, "dev", false, "select the dev release channel for `steiner update`")
	rootCmd.PersistentFlags().BoolVar(&flags.trustProjectConfig, "trust-project-config", false, "trust this project's config for this run without prompting")
	rootCmd.Flags().StringVar(&flags.resume, "resume", "", "resume a saved session by ID; omit value to list sessions")
	rootCmd.Flag("resume").NoOptDefVal = resumeListValue

	rootCmd.AddCommand(newVersionCommand())
	rootCmd.AddCommand(newACPCommand(flags))
	rootCmd.AddCommand(newConfigCommand(flags))
	rootCmd.AddCommand(newToolsCommand(flags))
	rootCmd.AddCommand(newSkillsCommand(flags))
	rootCmd.AddCommand(newModelCommand(flags))
	rootCmd.AddCommand(newModelMetadataCommand())
	rootCmd.AddCommand(newModelsCommand(flags))
	rootCmd.AddCommand(newCacheCommand(flags))
	rootCmd.AddCommand(newOneshotCommand(flags))
	rootCmd.AddCommand(newSandboxCommand(flags))
	rootCmd.AddCommand(newSandboxLaunchCommand())
	rootCmd.AddCommand(newSandboxSelfTestCommand())
	rootCmd.AddCommand(newWorktreesCommand(flags))
	rootCmd.AddCommand(newUpdateCommand())
	rootCmd.AddCommand(newLoginCommand())
	rootCmd.SetVersionTemplate(versionPanelString)
	return rootCmd
}

func newOneshotCommand(flags *cliFlags) *cobra.Command {
	var listRuns bool
	var resumeID string
	var resolveID string
	var resolveURL string
	var resolveRetry bool

	cmd := &cobra.Command{
		Use:   "oneshot [task]",
		Short: "Run an autonomous oneshot task",
		Long:  "Run the autonomous oneshot engine headlessly, resume a saved run, list resumable runs, or resolve the closeout outcome of a run awaiting manual resolution.",
		Args:  cobra.RangeArgs(0, 1),
		RunE: func(cmd *cobra.Command, args []string) error {
			listSet := listRuns
			resumeSet := cmd.Flags().Changed("resume")
			resolveSet := cmd.Flags().Changed("resolve")
			urlSet := cmd.Flags().Changed("url")
			// An explicit --retry=false supplies no outcome, so it must not count
			// as the retry half of the resolve flag pair.
			retrySet := resolveRetry && cmd.Flags().Changed("retry")

			if urlSet && retrySet {
				return errors.New("--url cannot be combined with --retry")
			}
			if urlSet && !resolveSet {
				return errors.New("--url requires --resolve")
			}
			if retrySet && !resolveSet {
				return errors.New("--retry requires --resolve")
			}

			if listSet {
				if resumeSet {
					return fmt.Errorf("--list cannot be combined with --resume")
				}
				if resolveSet {
					return errors.New("--list cannot be combined with --resolve")
				}
				if len(args) > 0 {
					return fmt.Errorf("--list does not take a task")
				}
				return runOneshotList(cmd)
			}

			task := strings.TrimSpace(strings.Join(args, " "))
			if resumeSet {
				if resolveSet {
					return errors.New("--resume cannot be combined with --resolve")
				}
				if task != "" {
					return fmt.Errorf("--resume cannot be combined with a task")
				}
				if strings.TrimSpace(resumeID) == "" {
					return fmt.Errorf("--resume requires a run id")
				}
				return runOneshotResume(cmd, flags, resumeID)
			}

			if resolveSet {
				if task != "" {
					return errors.New("--resolve cannot be combined with a task")
				}
				if urlSet == retrySet {
					return errors.New("--resolve requires exactly one of --url or --retry")
				}
				return runOneshotResolve(cmd, flags, resolveID, resolveURL, resolveRetry)
			}

			if task == "" {
				return errors.New("oneshot requires a task, --resume <id>, --list, or --resolve <id>")
			}
			return runOneshotTask(cmd, flags, task)
		},
	}

	cmd.Flags().BoolVar(&listRuns, "list", false, "list resumable oneshot runs")
	cmd.Flags().StringVar(&resumeID, "resume", "", "resume a oneshot run by ID")
	cmd.Flags().StringVar(&resolveID, "resolve", "", "resolve the closeout outcome of a oneshot run by ID")
	cmd.Flags().StringVar(&resolveURL, "url", "", "record an existing pull or merge request URL when resolving a run")
	cmd.Flags().BoolVar(&resolveRetry, "retry", false, "authorise one more closeout attempt when resolving a run")
	return cmd
}

func newVersionCommand() *cobra.Command {
	var short bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "Print the steiner version",
		Long:  "Print the steiner version information.\n\nUse --short for script-friendly output (bare version string only).",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if short {
				_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s\n", version)
				return err
			}
			printVersionPanel(cmd.OutOrStdout())
			return nil
		},
	}
	cmd.Flags().BoolVar(&short, "short", false, "print only the version string")
	return cmd
}

func newConfigCommand(flags *cliFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "config",
		Short: "Print the resolved configuration",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			loadOpts := config.LoadOptions{CLI: config.CLIOverrides{ConfigPath: flags.configPath}}
			insp, err := inspectProject(loadOpts)
			if err != nil {
				return fmt.Errorf("inspect project config: %w", err)
			}
			if insp.StoreNotice != "" {
				fmt.Fprintln(cmd.ErrOrStderr(), insp.StoreNotice)
			}

			resolved, err := config.Load(config.LoadOptions{
				CLI: config.CLIOverrides{
					ConfigPath: flags.configPath,
					Model:      flags.model,
					Profile:    flags.profile,
					Verbose:    flags.verbose,
					Unsafe:     flags.unsafe,
					Set:        flags.set,
				},
				// steiner config always shows the resolved config, including an
				// untrusted project layer, without prompting or persisting trust.
				ProjectTrust: config.ProjectTrustTrusted,
			})
			if err != nil {
				return err
			}

			if !insp.Trusted {
				fmt.Fprintf(cmd.OutOrStdout(), "# project %s is NOT trusted\n", insp.ProjectRoot)
			}

			data, err := yaml.Marshal(resolved)
			if err != nil {
				return err
			}

			_, err = fmt.Fprint(cmd.OutOrStdout(), string(data))
			return err
		},
	}
}

func newToolsCommand(flags *cliFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "tools",
		Short: "List configured tools",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rt, err := buildRuntime(cmd.Context(), cmd, flags)
			if err != nil {
				return err
			}
			defer closeRuntime(&rt)
			renderNames(output.NewStream(cmd.OutOrStdout()), "tools", rt.toolNames)
			return nil
		},
	}
}

func newSkillsCommand(flags *cliFlags) *cobra.Command {
	return &cobra.Command{
		Use:   "skills",
		Short: "List discovered skills",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			rt, err := buildRuntime(cmd.Context(), cmd, flags)
			if err != nil {
				return err
			}
			defer closeRuntime(&rt)
			renderNames(output.NewStream(cmd.OutOrStdout()), "skills", rt.skillNames)
			return nil
		},
	}
}

func renderNames(stream *output.EventStream, heading string, names []string) {
	if stream == nil {
		return
	}
	if len(names) == 0 {
		stream.Printf("no %s configured\n", heading)
		return
	}
	stream.Printf("%s:\n", heading)
	for _, name := range names {
		stream.Printf("  %s\n", name)
	}
}

func runListSessions(cmd *cobra.Command, _ *cliFlags) error {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("get home dir: %w", err)
	}

	sessionPath := filepath.Join(homeDir, ".config", "steiner", "sessions")
	store, err := session.NewStore(sessionPath)
	if err != nil {
		return fmt.Errorf("load session store: %w", err)
	}

	entries, err := store.List()
	if err != nil {
		return fmt.Errorf("list sessions: %w", err)
	}

	out := output.NewStream(cmd.OutOrStdout())
	if len(entries) == 0 {
		out.Printf("no sessions\n")
		return nil
	}

	out.Printf("%-4s %-80s %-20s %-12s %s\n", "#", "Title", "Model", "Updated", "ID")
	for i, entry := range entries {
		title := entry.Title
		if len(title) > 80 {
			title = title[:77] + "..."
		}
		relTime := formatRelativeTime(entry.UpdatedAt)
		out.Printf("%-4d %-80s %-20s %-12s %s\n", i, title, entry.Model, relTime, entry.ID)
	}

	return nil
}

func formatRelativeTime(t time.Time) string {
	now := time.Now()
	diff := now.Sub(t)

	if diff < 0 {
		return "in future"
	}

	const (
		minute = 60 * time.Second
		hour   = 60 * minute
		day    = 24 * hour
		week   = 7 * day
	)

	switch {
	case diff < minute:
		return "just now"
	case diff < hour:
		return fmt.Sprintf("%dm ago", int(diff/minute))
	case diff < day:
		return fmt.Sprintf("%dh ago", int(diff/hour))
	case diff < week:
		return fmt.Sprintf("%dd ago", int(diff/day))
	default:
		return t.Format("Jan 2, 2006")
	}
}
