package mcp

import (
	"errors"
	"os/exec"
)

// maxErrorChainWalk bounds chainExitErrsAll so a self-referencing Unwrap chain
// is rejected instead of looping.
const maxErrorChainWalk = 100

// chainExitErrsAll reports whether every exit error that err exposes satisfies
// accept. It inspects err directly, through the node's own As method, and
// along single Unwrap links, stopping at the first join: join branches are
// judged by joinBranchesAll and the classifier recursion. A nil or typed-nil
// exit error is rejected, since it has no status to accept. The walk is bounded
// so a cyclic Unwrap chain cannot hang.
func chainExitErrsAll(err error, accept func(*exec.ExitError) bool) bool {
	for depth := 0; err != nil; depth++ {
		if depth > maxErrorChainWalk {
			return false
		}
		if exitErr, ok := err.(*exec.ExitError); ok { //nolint:errorlint // direct node check: errors.As would traverse the chain
			if exitErr == nil || !accept(exitErr) {
				return false
			}
		}
		if adapter, ok := err.(interface{ As(any) bool }); ok {
			var exitErr *exec.ExitError
			if adapter.As(&exitErr) && exitErr != nil && !accept(exitErr) {
				return false
			}
		}
		if _, ok := err.(interface{ Unwrap() []error }); ok {
			return true
		}
		err = errors.Unwrap(err)
	}
	return true
}

// reachableJoin follows single-error Unwrap links from err and reports the
// branches of the first multi-error node it reaches.
func reachableJoin(err error) ([]error, bool) {
	for err != nil {
		if joined, ok := err.(interface{ Unwrap() []error }); ok {
			return joined.Unwrap(), true
		}
		err = errors.Unwrap(err)
	}
	return nil, false
}

// joinBranchesAll reports whether err reaches no join, or reaches a non-empty
// join whose branches all satisfy accept. A join below any number of single
// wrappers is inspected branch by branch, so a wrapper's own Is, As, or text
// cannot approve a join that carries a branch accept rejects. A nil branch is
// rejected: only a real error can be an accepted outcome.
func joinBranchesAll(err error, accept func(error) bool) bool {
	branches, ok := reachableJoin(err)
	if !ok {
		return true
	}
	if len(branches) == 0 {
		return false
	}
	for _, branch := range branches {
		if branch == nil || !accept(branch) {
			return false
		}
	}
	return true
}
