//go:build unix

package usagestats

import (
	"fmt"

	"golang.org/x/sys/unix"
)

type unixFileLocker struct{}

func newFileLocker() fileLocker {
	return &unixFileLocker{}
}

// lock flocks the descriptor the store opened on its sibling lock file; the
// data path is unused because flock follows the descriptor.
func (*unixFileLocker) lock(fd uintptr, _ string) error {
	if err := unix.Flock(int(fd), unix.LOCK_EX); err != nil {
		return fmt.Errorf("flock: %w", err)
	}
	return nil
}

func (*unixFileLocker) unlock(fd uintptr, _ string) error {
	if err := unix.Flock(int(fd), unix.LOCK_UN); err != nil {
		return fmt.Errorf("funlock: %w", err)
	}
	return nil
}
