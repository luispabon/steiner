package builtin

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/luispabon/steiner/internal/tool"
)

// mutateStateIntent selects whether loading a file state may consult
// Env.FileReader. Delete and move act on disk, so both ends load a local
// snapshot; a move still checks its source against the editor buffer before
// the local move.
type mutateStateIntent uint8

const (
	stateIntentContent mutateStateIntent = iota
	stateIntentLocal
)

// readStateContent returns the pre-call bytes for an existing non-directory
// file. Content operations and the read tool both pass the resolved commit
// path to the reader, so a symlink and its target share one editor identity;
// local-only operations and nil-hook reads use the original path. A reader
// error propagates without falling back to local disk.
func (p *mutatePlanner) readStateContent(state *mutateFileState, mode fs.FileMode, intent mutateStateIntent) ([]byte, bool, error) {
	if intent == stateIntentContent && p.env.FileReader != nil && mode.IsRegular() {
		content, handled, err := p.env.FileReader.ReadFile(p.ctx, state.commitPath())
		if err != nil {
			return nil, false, err
		}
		if handled {
			return content, true, nil
		}
	}
	content, err := os.ReadFile(state.path)
	if err != nil {
		return nil, false, err
	}
	return content, false, nil
}

// checkMoveSourceSaved refuses a move whose source differs from the editor
// buffer. Move commits to disk, so leaving unsaved editor bytes behind would
// silently discard them. The source was loaded locally, so its original bytes
// are the on-disk snapshot to compare against. A reader error fails this move
// only, leaving the rest of the batch to plan.
func (p *mutatePlanner) checkMoveSourceSaved(state *mutateFileState) error {
	if p.env.FileReader == nil || !state.originalExists || state.isDir {
		return nil
	}
	content, handled, err := p.env.FileReader.ReadFile(p.ctx, state.commitPath())
	if err != nil {
		return fmt.Errorf("move %s: cannot check editor state: %w", state.displayPath, err)
	}
	if handled && !bytes.Equal(content, state.original) {
		return fmt.Errorf("%s: file has unsaved changes in the editor; save it before moving", state.displayPath)
	}
	return nil
}

// committerRoutes reports whether Env.FileCommitter serves path. A FileRouter
// reports its own routing errors; a plain FileCommitter answers with Handles.
func (p *mutatePlanner) committerRoutes(path string) (bool, error) {
	if p.env.FileCommitter == nil {
		return false, nil
	}
	if router, ok := p.env.FileCommitter.(FileRouter); ok {
		return router.RouteFile(path)
	}
	return p.env.FileCommitter.Handles(path), nil
}

// writeRoutes reports whether a planned content write commits through
// Env.FileCommitter. Paths touched by a local-only operation (delete; either
// end of a move) and symlink recreation stay local because the committer
// interface cannot express removal or link creation.
func (p *mutatePlanner) writeRoutes(state *mutateFileState) (bool, error) {
	if !state.exists || state.localIntent {
		return false, nil
	}
	return p.committerRoutes(state.commitPath())
}

// checkLocalWriteStillLocal rechecks a content write planned local just before
// it reaches disk. If the route now reaches the committer, or cannot be
// resolved, the write aborts: its bytes are never sent to another channel.
func (p *mutatePlanner) checkLocalWriteStillLocal(state *mutateFileState) error {
	routed, err := p.writeRoutes(state)
	if err != nil {
		return fmt.Errorf("route %s: %w", state.displayPath, err)
	}
	if routed {
		return fmt.Errorf("refusing to write %s: its file route changed to the editor after planning; retry", state.displayPath)
	}
	return nil
}

// stateRouted reports whether a state's operations are tied to the hook: its
// bytes came from the reader, or the committer handles its write path. It is
// used for mixed-chain rejection, where a hook-read state counts as routed
// even with a reader-only Env.
func (p *mutatePlanner) stateRouted(state *mutateFileState) (bool, error) {
	if state.hooked {
		return true, nil
	}
	return p.committerRoutes(state.commitPath())
}

// batchRoutesOps reports whether any planned state change commits through a
// workspace hook. Request-cancellation guards apply only to such batches, so a
// nil-hook local commit keeps the behavior it had before routing existed.
func batchRoutesOps(states []*mutateFileState) bool {
	for _, state := range states {
		if state.hooked || state.routed {
			return true
		}
	}
	return false
}

// checkOperationConflict rejects a delete or move that would compose with a
// hook-routed content operation on the same path, and a content operation that
// would compose with a local-only operation on a hook-routed path. Editor
// buffers and disk cannot be mixed in one transaction without losing bytes, so
// the caller must split the call.
func (p *mutatePlanner) checkOperationConflict(index int, op MutateOperation, opType string) error {
	switch opType {
	case "create", "write", "replace":
		return p.checkPathConflict(index, opType, op.Path, false)
	case "delete_file":
		return p.checkPathConflict(index, opType, op.Path, true)
	case "move":
		if err := p.checkPathConflict(index, opType, op.From, true); err != nil {
			return err
		}
		return p.checkPathConflict(index, opType, op.To, true)
	default:
		return nil
	}
}

func (p *mutatePlanner) checkPathConflict(index int, opType, rawPath string, localOp bool) error {
	if rawPath == "" {
		return nil
	}
	absPath, err := p.resolvePath(rawPath)
	if err != nil {
		return nil // the operation reports its own path error
	}
	state, ok := p.states[absPath]
	if !ok {
		return nil
	}
	intentConflict := state.localIntent
	if localOp {
		intentConflict = state.contentIntent
	}
	if !intentConflict {
		return nil
	}
	routed, err := p.stateRouted(state)
	if err != nil {
		return fmt.Errorf("mutate: operation %d %s: route %s: %w: %w", index, opType, state.displayPath, errMutateFatal, err)
	}
	if !routed {
		return nil
	}
	return fmt.Errorf("mutate: operation %d %s: %s mixes hook-backed edits with local deletes or moves; split into separate mutate calls", index, opType, state.displayPath)
}

// checkResolvedFileConflicts rejects a routed content write and any local
// delete, move, or write that name the same resolved file, including through a
// symlink or a symlinked parent directory, in one commit. Editor buffers and
// disk cannot be mixed in one transaction without losing bytes, so the caller
// must split the call.
func checkResolvedFileConflicts(states []*mutateFileState, routes []bool) (mutateCommitFailure, error) {
	// With no routed state nothing can be mixed, so no path is resolved.
	if !slices.Contains(routes, true) {
		return mutateCommitFailure{}, nil
	}
	files := make([]string, len(states))
	for i, state := range states {
		file, err := state.resolvedFile()
		if err != nil {
			return mutateCommitFailure{op: "write", path: state.displayPath}, fmt.Errorf("resolve %s: %w: %w", state.displayPath, errMutateFatal, err)
		}
		files[i] = file
	}
	for i := range states {
		if routes[i] {
			continue
		}
		for j, content := range states {
			if routes[j] && files[i] == files[j] {
				failure := mutateCommitFailure{op: "write", path: content.displayPath}
				return failure, fmt.Errorf("mutate: %s mixes a hook-backed edit with a local delete, move, or write of the same file; split into separate mutate calls", content.displayPath)
			}
		}
	}
	// Two routed states on one resolved file would commit twice against the
	// same snapshot, so reject that alias too.
	for i := range states {
		if !routes[i] {
			continue
		}
		for j := i + 1; j < len(states); j++ {
			if routes[j] && files[i] == files[j] {
				failure := mutateCommitFailure{op: "write", path: states[i].displayPath}
				return failure, fmt.Errorf("mutate: %s and %s are both hook-backed edits of the same file; split into separate mutate calls", states[i].displayPath, states[j].displayPath)
			}
		}
	}
	return mutateCommitFailure{}, nil
}

// resolvedFile returns the file a state can change, with symlinks resolved. A
// final-component symlink uses its write target, so its entry operations keep
// the conflict identity they had before. Otherwise only a symlinked parent
// directory can alias the file, so the parent is resolved and the base name kept.
func (s *mutateFileState) resolvedFile() (string, error) {
	if s.writePath != "" {
		return s.writePath, nil
	}
	dir, err := tool.ResolvePathWithMissing(filepath.Dir(s.path))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(s.path)), nil
}

// markOperationIntent records which view of a path an applied operation used,
// so later operations in the same call can detect a conflicting chain.
func (p *mutatePlanner) markOperationIntent(op MutateOperation, opType string) {
	switch opType {
	case "create", "write", "replace":
		p.markStateIntent(op.Path, false)
	case "delete_file":
		p.markStateIntent(op.Path, true)
	case "move":
		p.markStateIntent(op.From, true)
		p.markStateIntent(op.To, true)
	}
}

func (p *mutatePlanner) markStateIntent(rawPath string, local bool) {
	absPath, err := p.resolvePath(rawPath)
	if err != nil {
		return
	}
	state, ok := p.states[absPath]
	if !ok {
		return
	}
	if local {
		state.localIntent = true
	} else {
		state.contentIntent = true
	}
}
