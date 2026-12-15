package builtin

import (
	"context"
	"fmt"
	"io/fs"
	"os"
)

// mutateStateIntent selects whether loading a file state may consult
// Env.FileReader. Delete and move act on disk, so both ends load a local
// snapshot without calling the reader.
type mutateStateIntent uint8

const (
	stateIntentContent mutateStateIntent = iota
	stateIntentLocal
)

// context returns the request context for planner hook calls and commit.
// Direct test planners that never set ctx fall back to Background.
func (p *mutatePlanner) context() context.Context {
	if p.ctx == nil {
		return context.Background()
	}
	return p.ctx
}

// readStateContent returns the pre-call bytes for an existing non-directory
// file. Content operations and the read tool both pass the resolved commit
// path to the reader, so a symlink and its target share one editor identity;
// local-only operations and nil-hook reads use the original path. A reader
// error propagates without falling back to local disk.
func (p *mutatePlanner) readStateContent(state *mutateFileState, mode fs.FileMode, intent mutateStateIntent) ([]byte, bool, error) {
	if intent == stateIntentContent && p.env.FileReader != nil && mode.IsRegular() {
		content, handled, err := p.env.FileReader.ReadFile(p.context(), state.commitPath())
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

// routesWrite reports whether a planned content write commits through
// Env.FileCommitter. Paths touched by a local-only operation (delete; either
// end of a move) and symlink recreation stay local because the committer
// interface cannot express removal or link creation.
func (p *mutatePlanner) routesWrite(state *mutateFileState) bool {
	if !state.exists || state.localIntent || p.env.FileCommitter == nil {
		return false
	}
	return p.env.FileCommitter.Handles(state.commitPath())
}

// stateRouted reports whether a state's operations are tied to the hook: its
// bytes came from the reader, or the committer handles its write path. It is
// used for mixed-chain rejection, where a hook-read state counts as routed
// even with a reader-only Env.
func (p *mutatePlanner) stateRouted(state *mutateFileState) bool {
	if state.hooked {
		return true
	}
	return p.env.FileCommitter != nil && p.env.FileCommitter.Handles(state.commitPath())
}

// batchRoutesOps reports whether any planned state change commits through a
// workspace hook. Request-cancellation guards apply only to such batches, so a
// nil-hook local commit keeps the behavior it had before routing existed.
func (p *mutatePlanner) batchRoutesOps(states []*mutateFileState) bool {
	for _, state := range states {
		if state.hooked || p.routesWrite(state) {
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
	conflict := false
	if localOp {
		conflict = state.contentIntent && p.stateRouted(state)
	} else {
		conflict = state.localIntent && p.stateRouted(state)
	}
	if !conflict {
		return nil
	}
	return fmt.Errorf("mutate: operation %d %s: %s mixes hook-backed edits with local deletes or moves; split into separate mutate calls", index, opType, state.displayPath)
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
