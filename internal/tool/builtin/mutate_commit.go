package builtin

import (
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
// entries so rollback can revalidate against it.
type mutateCommitted struct {
	snapshot *mutateFileState
	routed   bool
	written  []byte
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

	committed := make([]*mutateCommitted, 0, len(states))
	for _, state := range states {
		opType := "write"
		if !state.exists {
			opType = "delete_file"
		}
		snapshot := snapshots[state.path]
		written, routed, attempted, writeErr := p.applyState(state, snapshot)
		if writeErr == nil {
			committed = append(committed, &mutateCommitted{snapshot: snapshot, routed: routed, written: written})
			continue
		}
		failed := mutateCommitFailure{op: opType, path: state.displayPath}
		rollbackEntries := committed
		// A non-conflict committer error leaves this write uncertain; try to
		// restore the entry too. ErrFileChanged is a known no-write.
		if attempted && !errors.Is(writeErr, ErrFileChanged) {
			rollbackEntries = append(rollbackEntries, &mutateCommitted{snapshot: snapshot, routed: routed, written: written})
		}
		rollbackCtx, cancel := context.WithTimeout(context.WithoutCancel(p.context()), mutateRollbackTimeout)
		failedPaths, rollbackErr := rollbackMutate(rollbackCtx, rollbackEntries, p.env.FileCommitter)
		cancel()
		if rollbackErr != nil {
			return failedPaths, failed, errors.Join(writeErr, fmt.Errorf("rollback failed: %w", rollbackErr))
		}
		return nil, failed, writeErr
	}
	return nil, mutateCommitFailure{}, nil
}

// applyState performs one planned state change. written is the content sent to
// the committer, routed reports a committer write, and attempted reports that
// WriteFile was called so an uncertain error can be cleaned up explicitly.
func (p *mutatePlanner) applyState(state, snapshot *mutateFileState) (written []byte, routed, attempted bool, err error) {
	if !state.exists {
		if ctxErr := p.context().Err(); ctxErr != nil {
			return nil, false, false, ctxErr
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
	routed = p.routesWrite(state)
	if ctxErr := p.context().Err(); ctxErr != nil {
		return nil, routed, false, ctxErr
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
		return state.content, true, true, p.env.FileCommitter.WriteFile(p.context(), w)
	}
	if state.hooked && state.originalExists {
		// Hook bytes were the planning view; a local commit still needs the
		// pre-call disk bytes to restore if a later write fails.
		disk, readErr := os.ReadFile(state.commitPath())
		if readErr != nil {
			return nil, false, false, fmt.Errorf("read %q for rollback: %w", state.displayPath, readErr)
		}
		snapshot.original = append([]byte(nil), disk...)
	}
	if writeErr := writeFileAtomic(state.commitPath(), state.content, mode); writeErr != nil {
		return nil, false, false, writeErr
	}
	return nil, false, false, nil
}

func rollbackMutate(ctx context.Context, committed []*mutateCommitted, committer FileCommitter) ([]string, error) {
	var errs []string
	var failedPaths []string
	for i := len(committed) - 1; i >= 0; i-- {
		entry := committed[i]
		if entry.snapshot == nil {
			continue
		}
		var err error
		if entry.routed {
			err = rollbackRoutedEntry(ctx, entry, committer)
		} else {
			err = rollbackLocalEntry(entry.snapshot)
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
