// Package logrotate caps steiner's append-only log files by rotating them when
// a process opens the log.
//
// The process slog file, the MCP and LSP server logs, the delegation trace log
// and the provider stream-error log are opened with O_APPEND and never rotate
// mid-session, so each writer calls RotateIfLarge immediately before opening.
// Once the existing file has reached the size cap it becomes path.1, older
// generations shift up, and the writer starts a fresh file.
package logrotate

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/luispabon/steiner/internal/filelock"
)

const (
	// DefaultMaxBytes is the size at which a steiner log file rotates.
	DefaultMaxBytes int64 = 20 << 20
	// DefaultKeep is the number of rotated generations kept beside a log file.
	DefaultKeep = 2
)

// rotateLockSuffix names the sibling lock file guarding one log's rotation.
const rotateLockSuffix = ".rotate.lock"

// rotationClaims holds the cleaned absolute paths this process has claimed for
// rotation, so each log rotates at most once per process.
var (
	rotationMu     sync.Mutex
	rotationClaims = map[string]struct{}{}
)

// claimRotation records key as claimed in this process and reports whether the
// caller is the first to claim it.
func claimRotation(key string) bool {
	rotationMu.Lock()
	defer rotationMu.Unlock()
	if _, seen := rotationClaims[key]; seen {
		return false
	}
	rotationClaims[key] = struct{}{}
	return true
}

// rotationKey returns the cleaned absolute form of path, so relative and
// absolute spellings of one log share a claim.
func rotationKey(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	return abs
}

// RotateIfLarge rotates path when it is at least maxBytes large, keeping keep
// generations: path.1 is the newest and path.<keep> the oldest, and content
// beyond keep is dropped. A path that is missing, is smaller than maxBytes, or
// is empty returns nil. A non-positive maxBytes or a keep below 1 disables
// rotation.
//
// A process rotates a given log path at most once. The first call that reaches
// the size check claims the cleaned absolute path, whether or not it rotated,
// and every later call for that path in the same process returns nil. A live
// writer in this process may still hold the file open, for example an
// interactive session whose oneshot phase builds a runtime in-process, so a
// second rename would split the log across two files. A log that grows past
// maxBytes while its process runs therefore rotates on the next process start.
// A stat failure claims nothing, so a later open in the same process can still
// rotate the log.
//
// The shift is guarded by a non-blocking internal/filelock lock on
// path.rotateLockSuffix, created only when a rotation is due. While another
// process holds that lock, RotateIfLarge returns nil without rotating, and the
// path stays claimed for this process. So processes sharing one project rotate
// the log at most once. On a platform or filesystem without advisory locking
// the shift runs unprotected, which can drop one generation of a log several
// processes open at the same moment.
//
// Every failure is returned: the caller opens its log either way and decides
// how to report it.
func RotateIfLarge(path string, maxBytes int64, keep int) error {
	if path == "" || maxBytes <= 0 || keep < 1 {
		return nil
	}
	large, err := atLeast(path, maxBytes)
	if err != nil {
		return err
	}
	if !claimRotation(rotationKey(path)) || !large {
		return nil
	}
	lock, err := filelock.TryAcquire(path + rotateLockSuffix)
	if err != nil {
		if errors.Is(err, filelock.ErrLocked) {
			return nil
		}
		return fmt.Errorf("acquire rotate lock: %w", err)
	}
	defer func() {
		// A failed release only holds the descriptor until process exit.
		_ = lock.Release()
	}()
	// Re-check under the lock: a peer may have rotated between the stat above
	// and the acquisition.
	large, err = atLeast(path, maxBytes)
	if err != nil || !large {
		return err
	}
	return shiftGenerations(path, keep)
}

// atLeast reports whether path exists and is at least maxBytes large. A missing
// file is not large.
func atLeast(path string, maxBytes int64) (bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat log file: %w", err)
	}
	return info.Size() >= maxBytes, nil
}

// shiftGenerations renames path.<keep-1> to path.<keep> down to path to path.1,
// dropping the oldest content beyond keep. It stops at the first failed rename
// so path itself is untouched when an older generation cannot move.
func shiftGenerations(path string, keep int) error {
	for i := keep - 1; i >= 1; i-- {
		if err := renameGeneration(path+"."+strconv.Itoa(i), path+"."+strconv.Itoa(i+1)); err != nil {
			return err
		}
	}
	if err := os.Rename(path, path+".1"); err != nil {
		return fmt.Errorf("rotate log file: %w", err)
	}
	return removeOldGenerations(path, keep)
}

// removeOldGenerations deletes the purely numeric generations above keep,
// regardless of gaps in the numbering, so a missing slot cannot shield older
// content from being dropped. Siblings whose name after the base prefix is not
// all digits, such as app.log.2.tmp, are left alone. It attempts every
// matching generation and reports the first removal failure after the full
// pass; a missing directory is not an error.
func removeOldGenerations(path string, keep int) error {
	dir := filepath.Dir(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read log directory: %w", err)
	}
	base := filepath.Base(path)
	var firstErr error
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasPrefix(name, base+".") {
			continue
		}
		suffix := name[len(base)+1:]
		if suffix == "" || !isASCIIDigits(suffix) {
			continue
		}
		// An absurdly long digit string fails Atoi; treat it as no generation.
		gen, convErr := strconv.Atoi(suffix)
		if convErr != nil || gen <= keep {
			continue
		}
		if rmErr := os.Remove(filepath.Join(dir, name)); rmErr != nil && firstErr == nil {
			firstErr = fmt.Errorf("remove rotated log file: %w", rmErr)
		}
	}
	return firstErr
}

func isASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// renameGeneration moves one rotated generation up a slot, treating a missing
// source as nothing to shift.
func renameGeneration(from, to string) error {
	if _, err := os.Stat(from); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat rotated log file: %w", err)
	}
	if err := os.Rename(from, to); err != nil {
		return fmt.Errorf("shift rotated log file: %w", err)
	}
	return nil
}
