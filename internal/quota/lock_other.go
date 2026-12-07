//go:build !unix && !windows

package quota

func lockFile(uintptr, string) error {
	return errLockingUnsupported
}

func unlockFile(uintptr) error {
	return nil
}
