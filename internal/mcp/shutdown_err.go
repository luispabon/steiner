package mcp

import "errors"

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
