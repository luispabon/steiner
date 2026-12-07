//go:build !windows

package prefs

import "os"

// syncDir flushes the directory so the rename that replaced prefs.yaml is
// durable. On ext4, XFS and other Unix filesystems the rename is not on disk
// until the directory itself is fsynced.
func syncDir(dir string) error {
	dirf, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() {
		_ = dirf.Close()
	}()
	return dirf.Sync()
}
