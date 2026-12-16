package builtin

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

type mutateFileState struct {
	path string
	// writePath is where content is committed when path is a symlink: the
	// fully resolved target, already re-validated through the path policy.
	// Empty for regular files. delete_file and move act on path (the link
	// itself), never on writePath.
	writePath string
	// linkDest is the raw Readlink value when path is a symlink, kept so a
	// rolled-back delete_file can recreate the link.
	linkDest       string
	displayPath    string
	originalExists bool
	originalIsDir  bool
	originalMode   os.FileMode
	original       []byte
	exists         bool
	isDir          bool
	content        []byte
	touched        bool
	needsParent    bool
	// hooked reports whether FileReader supplied the planned bytes. Hook
	// bytes are the planning and committer view; a hooked state that commits
	// locally snapshots disk bytes separately for rollback.
	hooked bool
	// localIntent is set once a delete or move touches the state, and
	// contentIntent once a create, write or replace does, so mixed chains on
	// one hook-routed path can be rejected.
	localIntent   bool
	contentIntent bool
	// routed is the write route selected when the state was loaded for content.
	// Commit rechecks it and rejects a mismatch instead of falling back to disk.
	routed bool
}

func (p *mutatePlanner) stateFor(rawPath string, intent mutateStateIntent) (*mutateFileState, error) {
	absPath, err := p.resolvePath(rawPath)
	if err != nil {
		return nil, err
	}
	if state, ok := p.states[absPath]; ok {
		return state, nil
	}
	state := &mutateFileState{path: absPath, displayPath: p.displayPathFor(absPath)}
	if err := p.resolveSymlink(state); err != nil {
		return nil, err
	}
	if intent == stateIntentContent {
		// Record the route now so commit rejects a route that changed since planning.
		routed, routeErr := p.committerRoutes(state.commitPath())
		if routeErr != nil {
			return nil, fmt.Errorf("route %q: %w: %w", state.displayPath, errMutateFatal, routeErr)
		}
		state.routed = routed
	}
	info, err := os.Stat(absPath)
	switch {
	case err == nil:
		state.originalExists = true
		state.exists = true
		state.originalIsDir = info.IsDir()
		state.isDir = info.IsDir()
		state.originalMode = info.Mode().Perm()
		if !info.IsDir() {
			content, hooked, readErr := p.readStateContent(state, info.Mode(), intent)
			if readErr != nil {
				return nil, fmt.Errorf("read %q: %w: %w", state.displayPath, errMutateFatal, readErr)
			}
			state.hooked = hooked
			state.original = append([]byte(nil), content...)
			state.content = append([]byte(nil), content...)
		}
	case errors.Is(err, os.ErrNotExist):
		state.originalMode = 0o644
	default:
		return nil, fmt.Errorf("stat %q: %w: %w", state.displayPath, errMutateFatal, err)
	}
	p.states[absPath] = state
	return state, nil
}

// resolveSymlink records the write target of state.path when it is a symlink.
// The policy check in resolvePath covers the link path (and canonical
// containment), but blocked and writable-allowlist prefixes are lexical, so the
// resolved target is passed back through the same policy as a writable path.
// A dangling link is rejected: writing would otherwise create a file at a
// location the caller never named.
func (p *mutatePlanner) resolveSymlink(state *mutateFileState) error {
	fi, err := os.Lstat(state.path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return nil // absent or not a link; stateFor's stat handles the rest
	}
	dest, err := os.Readlink(state.path)
	if err != nil {
		return fmt.Errorf("read symlink %q: %w: %w", state.displayPath, errMutateFatal, err)
	}
	target, err := filepath.EvalSymlinks(state.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s is a dangling symlink to %q; refusing to write through it", state.displayPath, dest)
		}
		return fmt.Errorf("resolve symlink %q: %w: %w", state.displayPath, errMutateFatal, err)
	}
	if p.env.PathPolicy != nil {
		if target, err = p.env.PathPolicy.ResolvePath(target, true); err != nil {
			return fmt.Errorf("symlink %s target: %w", state.displayPath, err)
		}
	}
	state.linkDest = dest
	state.writePath = target
	return nil
}

// commitPath is the filesystem path content is written to.
func (s *mutateFileState) commitPath() string {
	if s.writePath != "" {
		return s.writePath
	}
	return s.path
}

// displayPathFor mirrors the display-path resolution stateFor applies when
// creating a new mutateFileState, for use where a failure needs a display
// path without a state (the plan loop's cascading-failure bookkeeping).
func (p *mutatePlanner) displayPathFor(absPath string) string {
	displayPath := relDisplayPath(p.env.WorkDir, absPath)
	if p.env.PathPolicy != nil {
		dp := p.env.PathPolicy.DisplayPath(absPath)
		if dp != absPath {
			displayPath = dp
		}
	}
	return displayPath
}

// snapshotMutateStates deep-copies states so a failed operation's in-memory
// edits can be discarded without disturbing state committed by operations
// that planned cleanly earlier in the same call.
func snapshotMutateStates(states map[string]*mutateFileState) map[string]*mutateFileState {
	out := make(map[string]*mutateFileState, len(states))
	for path, state := range states {
		copyState := *state
		copyState.content = append([]byte(nil), state.content...)
		copyState.original = append([]byte(nil), state.original...)
		out[path] = &copyState
	}
	return out
}

func (p *mutatePlanner) resolvePath(rawPath string) (string, error) {
	if p.env.PathPolicy != nil {
		resolved, err := p.env.PathPolicy.ResolvePath(rawPath, true)
		if err != nil {
			return "", err
		}
		return resolved, nil
	}
	return absWorkspacePath(p.env.WorkDir, rawPath)
}

func (p *mutatePlanner) resolvedDisplayPath(absPath string) string {
	if p.env.PathPolicy != nil {
		return p.env.PathPolicy.DisplayPath(absPath)
	}
	return absPath
}

func (p *mutatePlanner) isSandboxTmpPath(path string) bool {
	if p.env.PathPolicy == nil {
		return false
	}
	return p.env.PathPolicy.IsSandboxTmpPath(path)
}
