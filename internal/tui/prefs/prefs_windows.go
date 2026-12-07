//go:build windows

package prefs

import "os"

// syncDir checks that dir is reachable, then returns nil without flushing it.
// os.Open supplies a read-only directory handle, and FlushFileBuffers cannot
// flush a read-only handle, so this path cannot flush the directory and a saved
// rename carries no crash-durability guarantee here.
func syncDir(dir string) error {
	dirf, err := os.Open(dir)
	if err != nil {
		return err
	}
	// Only the open error is reported, as on Unix, where the close error of the
	// deferred Close was already ignored.
	defer func() {
		_ = dirf.Close()
	}()
	return nil
}
