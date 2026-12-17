package sandbox

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// tmpDirMaxAttempts bounds CreateTmpDir ID collision retries.
const tmpDirMaxAttempts = 8

// errTmpDirCollision reports that a generated sandbox tmp dir ID is already
// in use, so a fresh ID must be generated.
var errTmpDirCollision = errors.New("sandbox tmp dir id collision")

// tmpRandRead reads random bytes for sandbox tmp dir IDs; tests replace it.
var tmpRandRead = rand.Read

// CreateTmpDir generates a random 8-byte hex ID and creates a fresh
// session-scoped directory at parentDir/<id>. The parent chain is validated
// against a three-level root first. A generated ID that already exists belongs
// to another session, so a collision draws a new ID instead of removing the
// existing directory.
func CreateTmpDir(parentDir string) (string, error) {
	if err := EnsureDirectoryPath(filepath.Dir(filepath.Dir(filepath.Dir(parentDir))), parentDir); err != nil {
		return "", fmt.Errorf("unsafe sandbox tmp parent: %w", err)
	}
	for attempt := 0; attempt < tmpDirMaxAttempts; attempt++ {
		tmpDir, err := createTmpDirAttempt(parentDir)
		if err == nil {
			return tmpDir, nil
		}
		if !errors.Is(err, errTmpDirCollision) {
			return "", err
		}
	}
	return "", fmt.Errorf("create sandbox tmp dir: no unique id after %d attempts", tmpDirMaxAttempts)
}

// createTmpDirAttempt creates one random candidate directory, returning
// errTmpDirCollision when that ID is already taken.
func createTmpDirAttempt(parentDir string) (string, error) {
	var idBuf [8]byte
	if _, err := tmpRandRead(idBuf[:]); err != nil {
		return "", fmt.Errorf("generate sandbox tmp id: %w", err)
	}
	tmpDir := filepath.Join(parentDir, fmt.Sprintf("%x", idBuf[:]))
	if info, err := os.Lstat(tmpDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("unsafe sandbox tmp dir: %s is not a real directory", tmpDir)
		}
		return "", errTmpDirCollision
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("inspect sandbox tmp dir: %w", err)
	}
	if err := os.Mkdir(tmpDir, 0o755); err != nil {
		if os.IsExist(err) {
			return "", errTmpDirCollision
		}
		return "", fmt.Errorf("create sandbox tmp dir: %w", err)
	}
	return tmpDir, nil
}
