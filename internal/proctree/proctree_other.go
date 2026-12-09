//go:build !windows

package proctree

import (
	"errors"
	"os/exec"
)

// Tree is the process-tree handle on platforms without Job Object support.
type Tree struct{}

// Attach is not supported outside Windows.
func Attach(_ *exec.Cmd) (*Tree, error) {
	return nil, errors.New("process trees are only implemented on windows")
}

// Kill is a no-op on platforms without Job Object support.
func (t *Tree) Kill() error { return nil }

// Terminate is a no-op on platforms without Job Object support.
func (t *Tree) Terminate(_ uint32) error { return nil }

// Close is a no-op on platforms without Job Object support.
func (t *Tree) Close() error { return nil }
