package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/output"
)

// pruneCodeWorktree, pruneAllCodeWorktrees, and sweepStaleWorktreeDirs are the
// worktree entry points the command calls. Tests replace them to present
// degraded, unverified, or failing results.
var (
	pruneCodeWorktree      = delegation.PruneCodeWorktree
	pruneAllCodeWorktrees  = delegation.PruneAllCodeWorktrees
	sweepStaleWorktreeDirs = delegation.SweepStaleWorktreeDirs
)

func newWorktreesCommand(_ *cliFlags) *cobra.Command {
	var list bool
	var prune string
	var pruneAll bool

	cmd := &cobra.Command{
		Use:   "worktrees",
		Short: "List or prune code and documentor delegation worktrees",
		Long:  "Manage worktrees provisioned by the code and documentor sub-agent delegation.\n\nUse --list to show all provisioned worktrees, --prune <id> to remove a specific worktree by its ID (shown in --list output), or --prune-all to remove all worktrees.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			flagsSet := 0
			if list {
				flagsSet++
			}
			if prune != "" {
				flagsSet++
			}
			if pruneAll {
				flagsSet++
			}

			if flagsSet != 1 {
				return errors.New("specify exactly one of --list, --prune, or --prune-all")
			}

			projectRoot, err := os.Getwd()
			if err != nil {
				return fmt.Errorf("get working directory: %w", err)
			}

			if list {
				return runWorktreesList(cmd, projectRoot)
			}
			if prune != "" {
				return runWorktreesPrune(cmd, projectRoot, prune)
			}
			if pruneAll {
				return runWorktreesPruneAll(cmd, projectRoot)
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&list, "list", false, "list all provisioned worktrees")
	cmd.Flags().StringVar(&prune, "prune", "", "remove a worktree by its ID (copy from --list output)")
	cmd.Flags().BoolVar(&pruneAll, "prune-all", false, "remove all provisioned worktrees")
	return cmd
}

func runWorktreesList(cmd *cobra.Command, projectRoot string) error {
	worktrees, err := delegation.ListCodeWorktrees(cmd.Context(), projectRoot)
	if err != nil {
		return fmt.Errorf("list delegation worktrees: %w", err)
	}

	stream := output.NewStream(cmd.OutOrStdout())
	if len(worktrees) == 0 {
		stream.Printf("no worktrees provisioned\n")
		return nil
	}

	delegationBase, err := delegation.WorktreeBase(projectRoot)
	if err != nil {
		return fmt.Errorf("resolve project root: %w", err)
	}

	stream.Printf("%-50s %-30s %s\n", "ID", "Branch", "Path")
	for _, wt := range worktrees {
		relID, err := filepath.Rel(delegationBase, wt.Path)
		if err != nil {
			relID = wt.Path
		}
		stream.Printf("%-50s %-30s %s\n", relID, wt.Branch, wt.Path)
	}

	return nil
}

func runWorktreesPrune(cmd *cobra.Command, projectRoot, relID string) error {
	relID = strings.TrimSpace(relID)
	if relID == "" {
		return errors.New("--prune requires a non-empty worktree ID")
	}

	result, err := pruneCodeWorktree(cmd.Context(), projectRoot, relID)
	if err != nil {
		if errors.Is(err, delegation.ErrWorktreeInUse) || errors.Is(err, delegation.ErrWorktreeLockCheck) {
			if writeErr := writePruneSkip(cmd, relID, err); writeErr != nil {
				return writeErr
			}
			// The stderr line above is the whole report for a skip, so Cobra
			// does not repeat the error or its usage.
			cmd.SilenceErrors = true
			cmd.SilenceUsage = true
		}
		return fmt.Errorf("prune delegation worktree: %w", err)
	}

	if result.Unprotected {
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "warning: in-use protection unavailable on this filesystem; removing anyway"); err != nil {
			return err
		}
	}

	if result.Removed {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "removed worktree: %s\n", relID)
	} else {
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "no such worktree: %s (already removed or unknown)\n", relID)
	}
	return err
}

// writePruneSkip reports a skipped single prune on stderr.
func writePruneSkip(cmd *cobra.Command, relID string, err error) error {
	line := fmt.Sprintf("skipped worktree %s: %v", relID, err)
	if errors.Is(err, delegation.ErrWorktreeInUse) {
		line = fmt.Sprintf("skipped worktree %s: in use by a running steiner session", relID)
	}
	_, writeErr := fmt.Fprintln(cmd.ErrOrStderr(), line)
	return writeErr
}

func runWorktreesPruneAll(cmd *cobra.Command, projectRoot string) error {
	// Prune all.
	result, err := pruneAllCodeWorktrees(cmd.Context(), projectRoot)
	if err != nil {
		return fmt.Errorf("prune all delegation worktrees: %w", err)
	}

	if result.Unprotected {
		if _, err := fmt.Fprintln(cmd.ErrOrStderr(), "warning: in-use protection unavailable on this filesystem; removing anyway"); err != nil {
			return err
		}
	}
	for _, relID := range result.InUse {
		if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "skipped %s: in use by a running steiner session\n", relID); err != nil {
			return err
		}
	}
	for _, relID := range result.Unverified {
		if _, err := fmt.Fprintf(cmd.ErrOrStderr(), "skipped %s: could not check whether it is in use\n", relID); err != nil {
			return err
		}
	}

	_, err = fmt.Fprintf(cmd.OutOrStdout(), "removed %d worktree(s)\n", result.Removed)
	if err != nil {
		return err
	}

	// Prune leaves nothing behind for a worktree it deregisters, but older
	// leftovers and orphaned use-lock files can remain under the same base.
	sweep, err := sweepStaleWorktreeDirs(cmd.Context(), projectRoot, time.Now())
	if err != nil {
		return fmt.Errorf("sweep stale worktree leftovers: %w", err)
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(),
		"removed %d empty leftover dir(s) and %d stale worktree lock(s), %d left in place\n",
		sweep.RemovedDirs, sweep.RemovedLocks, sweep.Skipped)
	return err
}
