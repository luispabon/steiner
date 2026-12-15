package builtin

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// mutateRollbackTimeout bounds rollback work after a commit failure so
// cleanup survives request cancellation but cannot hang the call.
const mutateRollbackTimeout = 10 * time.Second

// mutateCommitFailure identifies which operation and path a commit-phase
// write failure belongs to, for the tool diagnostics stream.
type mutateCommitFailure struct {
	op   string
	path string
}

// mutateCommitted records one committed state change for reverse-order
// rollback. snapshot is a copy of the state with original bytes set to what
// rollback must restore; written holds the content just written for committer
// entries so rollback can revalidate against it; uncertain marks the write
// whose non-conflict error left its outcome unknown.
type mutateCommitted struct {
	snapshot  *mutateFileState
	routed    bool
	written   []byte
	uncertain bool
}

func (p *mutatePlanner) commit() (dirtyPaths []string, failure mutateCommitFailure, err error) {
	snapshots := make(map[string]*mutateFileState, len(p.states))
	states := make([]*mutateFileState, 0, len(p.states))
	for path, state := range p.states {
		if state.touched {
			copyState := *state
			copyState.content = append([]byte(nil), state.original...)
			snapshots[path] = &copyState
			states = append(states, state)
		}
	}
	sort.Slice(states, func(i, j int) bool { return states[i].path < states[j].path })

	routes, failure, err := p.preflightRoutes(states)
	if err != nil {
		return nil, failure, err
	}
	if failure, err := checkResolvedFileConflicts(states, routes); err != nil {
		return nil, failure, err
	}
	// Cancellation guards apply only to batches with routed operations so a
	// nil-hook local commit keeps its original behavior.
	guardCancel := batchRoutesOps(states)

	committed := make([]*mutateCommitted, 0, len(states))
	for _, state := range states {
		opType := "write"
		if !state.exists {
			opType = "delete_file"
		}
		snapshot := snapshots[state.path]
		written, routed, attempted, writeErr := p.applyState(state, guardCancel)
		if writeErr == nil {
			committed = append(committed, &mutateCommitted{snapshot: snapshot, routed: routed, written: written})
			continue
		}
		failed := mutateCommitFailure{op: opType, path: state.displayPath}
		rollbackEntries := committed
		// A non-conflict committer error leaves this write uncertain; try to
		// restore the entry too. ErrFileChanged and ErrFileNotWritten are known
		// no-writes.
		if attempted && !errors.Is(writeErr, ErrFileChanged) && !errors.Is(writeErr, ErrFileNotWritten) {
			rollbackEntries = append(rollbackEntries, &mutateCommitted{snapshot: snapshot, routed: routed, written: written, uncertain: true})
		}
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), mutateRollbackTimeout)
		failedPaths, rollbackErr := p.rollbackMutate(rollbackCtx, rollbackEntries)
		cancel()
		if rollbackErr != nil {
			return failedPaths, failed, errors.Join(writeErr, fmt.Errorf("rollback failed: %w", rollbackErr))
		}
		return nil, failed, writeErr
	}
	return nil, mutateCommitFailure{}, nil
}

// preflightRoutes rechecks each state's write route before any state is applied.
// A route that differs from the one selected at planning is rejected rather
// than served from disk. A hooked write no committer handles is refused too: the
// planner saw only the reader bytes, so a local write would overwrite disk bytes
// it never read. Preflighting every planned state keeps a mixed transaction from
// touching earlier files before the rejection.
func (p *mutatePlanner) preflightRoutes(states []*mutateFileState) ([]bool, mutateCommitFailure, error) {
	routes := make([]bool, len(states))
	for i, state := range states {
		failure := mutateCommitFailure{op: "write", path: state.displayPath}
		routed, routeErr := p.writeRoutes(state)
		if routeErr != nil {
			return nil, failure, fmt.Errorf("route %s: %w", state.displayPath, routeErr)
		}
		if routed != state.routed {
			return nil, failure, fmt.Errorf("refusing to write %s: its file route changed after planning; retry", state.displayPath)
		}
		if state.hooked && state.exists && !routed {
			return nil, failure, fmt.Errorf("refusing to write %s: workspace file reader supplied its content but no file committer handles the path", state.displayPath)
		}
		routes[i] = routed
	}
	return routes, mutateCommitFailure{}, nil
}

// applyState performs one planned state change. written is the content sent to
// the committer, routed reports a committer write, and attempted reports that
// WriteFile was called so an uncertain error can be cleaned up explicitly.
// guardCancel applies the request-cancellation check, which only routed
// batches carry.
func (p *mutatePlanner) applyState(state *mutateFileState, guardCancel bool) (written []byte, routed, attempted bool, err error) {
	if !state.exists {
		if guardCancel {
			if ctxErr := p.ctx.Err(); ctxErr != nil {
				return nil, false, false, ctxErr
			}
		}
		// Removes the link itself, never its target.
		removeErr := os.Remove(state.path)
		if errors.Is(removeErr, os.ErrNotExist) {
			removeErr = nil
		}
		return nil, false, false, removeErr
	}
	mode := state.originalMode
	if mode == 0 {
		mode = 0o644
	}
	routed = state.routed
	if guardCancel {
		if ctxErr := p.ctx.Err(); ctxErr != nil {
			return nil, routed, false, ctxErr
		}
	}
	// Without a committer no route can move, so this skips the route query entirely.
	if !routed && p.env.FileCommitter != nil {
		if err := p.checkLocalWriteStillLocal(state); err != nil {
			return nil, routed, false, err
		}
	}
	if state.needsParent {
		if mkErr := os.MkdirAll(filepath.Dir(state.path), 0o755); mkErr != nil {
			return nil, routed, false, mkErr
		}
	}
	if routed {
		w := FileWrite{
			Path:           state.commitPath(),
			Expected:       state.original,
			ExpectedExists: state.originalExists,
			Content:        state.content,
			Mode:           mode,
		}
		return state.content, true, true, p.env.FileCommitter.WriteFile(p.ctx, w)
	}
	if writeErr := writeFileAtomic(state.commitPath(), state.content, mode); writeErr != nil {
		return nil, false, false, writeErr
	}
	return nil, false, false, nil
}

func (p *mutatePlanner) rollbackMutate(ctx context.Context, committed []*mutateCommitted) ([]string, error) {
	var errs []string
	var failedPaths []string
	for i := len(committed) - 1; i >= 0; i-- {
		entry := committed[i]
		if entry.snapshot == nil {
			continue
		}
		var err error
		if entry.routed {
			err = rollbackRoutedEntry(ctx, entry, p.env.FileCommitter)
		} else {
			err = rollbackLocalEntry(entry.snapshot)
		}
		// An uncertain routed write that errored without changing the file can
		// fail its guarded rollback; the workspace reader can still prove the
		// original bytes remain, which makes the entry clean.
		if err != nil && entry.uncertain && p.provesOriginalBytes(ctx, entry.snapshot) {
			err = nil
		}
		if err != nil {
			errs = append(errs, err.Error())
			failedPaths = append(failedPaths, entry.snapshot.displayPath)
		}
	}
	if len(errs) > 0 {
		return failedPaths, errors.New(strings.Join(errs, "; "))
	}
	return nil, nil
}

// provesOriginalBytes reports whether the workspace reader serves path with
// the original bytes rollback would restore. A routed create has no original
// bytes the reader could prove, and a missing, unhandled, or failing reader
// never proves cleanliness, so those entries stay reported dirty.
func (p *mutatePlanner) provesOriginalBytes(ctx context.Context, snapshot *mutateFileState) bool {
	if p.env.FileReader == nil || !snapshot.originalExists || snapshot.originalIsDir {
		return false
	}
	content, handled, err := p.env.FileReader.ReadFile(ctx, snapshot.commitPath())
	return err == nil && handled && bytes.Equal(content, snapshot.original)
}

func rollbackRoutedEntry(ctx context.Context, entry *mutateCommitted, committer FileCommitter) error {
	snapshot := entry.snapshot
	if !snapshot.originalExists {
		// The committer has no delete method, so a routed create cannot be
		// removed locally without risking an editor buffer mismatch.
		return fmt.Errorf("cannot remove routed create %s through the file committer; delete it manually", snapshot.displayPath)
	}
	if snapshot.originalIsDir {
		return nil
	}
	if committer == nil {
		return fmt.Errorf("rollback %s: file committer is nil", snapshot.displayPath)
	}
	mode := snapshot.originalMode
	if mode == 0 {
		mode = 0o644
	}
	return committer.WriteFile(ctx, FileWrite{
		Path:           snapshot.commitPath(),
		Expected:       entry.written,
		ExpectedExists: true,
		Content:        snapshot.original,
		Mode:           mode,
	})
}

func rollbackLocalEntry(snapshot *mutateFileState) error {
	if !snapshot.originalExists {
		err := os.Remove(snapshot.path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if snapshot.originalIsDir {
		return nil
	}
	if !snapshot.exists && snapshot.linkDest != "" {
		// A deleted symlink is restored as a link, not a regular file.
		return os.Symlink(snapshot.linkDest, snapshot.path)
	}
	mode := snapshot.originalMode
	if mode == 0 {
		mode = 0o644
	}
	return os.WriteFile(snapshot.commitPath(), snapshot.original, mode)
}

// writeFileAtomic writes content to path atomically using a temp file in the same directory,
// then renaming it to the target path. This ensures that if the process dies mid-write,
// the original file remains untouched.
func writeFileAtomic(path string, content []byte, mode os.FileMode) (err error) {
	dir := filepath.Dir(path)
	f, createErr := os.CreateTemp(dir, ".mutate-*")
	if createErr != nil {
		return fmt.Errorf("create temp file: %w", createErr)
	}
	tmpName := f.Name()
	closed := false
	// err is the named return; every branch below assigns to it (not :=) so this
	// deferred cleanup — best-effort, errors intentionally discarded — actually
	// observes failures instead of a shadowed local staying nil.
	defer func() {
		if err != nil {
			if !closed {
				_ = f.Close()
			}
			_ = os.Remove(tmpName)
		}
	}()

	if _, err = f.Write(content); err != nil {
		return fmt.Errorf("write temp file: %w", err)
	}

	if err = f.Chmod(mode); err != nil {
		return fmt.Errorf("chmod temp file: %w", err)
	}

	if err = f.Sync(); err != nil {
		return fmt.Errorf("sync temp file: %w", err)
	}

	if err = f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	closed = true

	if err = os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename temp file to %q: %w", path, err)
	}

	return nil
}

func splitLinesPreserveEndings(text string) []string {
	if text == "" {
		return nil
	}
	parts := strings.SplitAfter(text, "\n")
	if parts[len(parts)-1] == "" {
		return parts[:len(parts)-1]
	}
	return parts
}

func appendUnique(values []string, value string) []string {
	if value == "" {
		return values
	}
	for _, existing := range values {
		if existing == value {
			return values
		}
	}
	return append(values, value)
}
