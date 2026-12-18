package delegation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// worktreeFingerprintMaxPaths caps how many dirty paths capture hashes.
const worktreeFingerprintMaxPaths = 2000

// worktreeFingerprintMaxFileBytes caps how much of one file capture hashes.
// Larger files are recorded as unhashed rather than read past the cap. Tests
// lower it to exercise the cap without a multi-megabyte fixture.
var worktreeFingerprintMaxFileBytes int64 = 64 << 20

const (
	worktreeFingerprintAbsent    = "absent"
	worktreeFingerprintDirectory = "directory"
	worktreeFingerprintSpecial   = "special"
	worktreeFingerprintUnhashed  = "unhashed"
	worktreeFingerprintUnsafe    = "unsafe"
)

// worktreeFingerprint captures the worktree HEAD and a content digest for each
// dirty path reported by git status.
type worktreeFingerprint struct {
	Head  string
	Files map[string]string
}

// captureWorktreeFingerprintHost reads the worktree's HEAD and dirty file
// contents without writing the git index or following symlinks out of root.
func captureWorktreeFingerprintHost(ctx context.Context, worktreePath string, options HostGitOptions) (worktreeFingerprint, error) {
	return captureWorktreeFingerprintHostWithLimit(ctx, worktreePath, options, worktreeFingerprintMaxPaths)
}

func captureWorktreeFingerprintHostWithLimit(ctx context.Context, worktreePath string, options HostGitOptions, limit int) (worktreeFingerprint, error) {
	headOut, err := gitOutputHost(ctx, worktreePath, options, "--no-optional-locks", "rev-parse", "HEAD")
	if err != nil {
		return worktreeFingerprint{}, fmt.Errorf("capture worktree fingerprint head: %w", err)
	}
	statusOut, err := gitOutputHost(ctx, worktreePath, options, "--no-optional-locks", "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return worktreeFingerprint{}, fmt.Errorf("capture worktree fingerprint status: %w", err)
	}

	paths := dedupeSortedPaths(parsePorcelainStatusPaths(statusOut))
	fingerprint := worktreeFingerprint{
		Head:  strings.TrimSpace(headOut),
		Files: make(map[string]string, len(paths)),
	}
	// One ancestor cache per capture spares dirty paths that share a parent
	// directory the same Lstat checks.
	ancestors := make(map[string]worktreeAncestorCheck)
	for i, relPath := range paths {
		if err := ctx.Err(); err != nil {
			return worktreeFingerprint{}, err
		}
		if i >= limit {
			fingerprint.Files[relPath] = worktreeFingerprintUnhashed
			continue
		}
		digest, err := fingerprintWorktreePath(worktreePath, relPath, ancestors)
		if err != nil {
			return worktreeFingerprint{}, err
		}
		fingerprint.Files[relPath] = digest
	}
	return fingerprint, nil
}

func dedupeSortedPaths(paths []string) []string {
	seen := make(map[string]struct{}, len(paths))
	unique := make([]string, 0, len(paths))
	for _, path := range paths {
		if path == "" {
			continue
		}
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		unique = append(unique, path)
	}
	sort.Strings(unique)
	return unique
}

// fingerprintWorktreePath fingerprints relPath under worktreePath. ancestors
// memoizes the Lstat of ancestor directories across the dirty paths of one
// capture; a nil map is valid for a single-path check.
func fingerprintWorktreePath(worktreePath, relPath string, ancestors map[string]worktreeAncestorCheck) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(relPath))
	if clean == "." || filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" || strings.HasPrefix(clean, string(filepath.Separator)) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return worktreeFingerprintUnsafe, nil
	}

	parts := strings.Split(clean, string(filepath.Separator))
	parent := worktreePath
	for _, part := range parts[:len(parts)-1] {
		parent = filepath.Join(parent, part)
		check, cached := ancestors[parent]
		if !cached {
			check = checkWorktreeAncestor(parent)
			if ancestors != nil {
				ancestors[parent] = check
			}
		}
		if check.err != nil {
			return "", fmt.Errorf("fingerprint worktree path %q: %w", relPath, check.err)
		}
		if check.marker != "" {
			return check.marker, nil
		}
	}

	return fingerprintWorktreeTarget(filepath.Join(worktreePath, clean), relPath)
}

// worktreeAncestorCheck is the memoized Lstat outcome for one ancestor
// directory. An empty marker means a real directory; otherwise the marker ends
// the walk for every path through it.
type worktreeAncestorCheck struct {
	marker string
	err    error
}

// checkWorktreeAncestor accepts only a real directory: a symlink is unsafe, and
// a missing or non-directory path is absent.
func checkWorktreeAncestor(path string) worktreeAncestorCheck {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return worktreeAncestorCheck{marker: worktreeFingerprintAbsent}
		}
		return worktreeAncestorCheck{err: err}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return worktreeAncestorCheck{marker: worktreeFingerprintUnsafe}
	}
	if !info.IsDir() {
		return worktreeAncestorCheck{marker: worktreeFingerprintAbsent}
	}
	return worktreeAncestorCheck{}
}

func fingerprintWorktreeTarget(target, relPath string) (string, error) {
	info, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return worktreeFingerprintAbsent, nil
		}
		return "", fmt.Errorf("fingerprint worktree path %q: %w", relPath, err)
	}
	switch {
	case info.Mode().IsRegular():
		return fingerprintWorktreeFile(target)
	case info.Mode()&os.ModeSymlink != 0:
		linkText, err := os.Readlink(target)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return worktreeFingerprintAbsent, nil
			}
			return "", fmt.Errorf("fingerprint worktree symlink %q: %w", relPath, err)
		}
		sum := sha256.Sum256([]byte(linkText))
		return "symlink:" + hex.EncodeToString(sum[:]), nil
	case info.IsDir():
		return worktreeFingerprintDirectory, nil
	default:
		return worktreeFingerprintSpecial, nil
	}
}

func fingerprintWorktreeFile(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return worktreeFingerprintAbsent, nil
		}
		return "", fmt.Errorf("open worktree file %q: %w", path, err)
	}
	// The handle is read-only, so a close failure cannot lose data.
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(file, worktreeFingerprintMaxFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("hash worktree file %q: %w", path, err)
	}
	if n > worktreeFingerprintMaxFileBytes {
		return worktreeFingerprintUnhashed, nil
	}
	return "sha256:" + hex.EncodeToString(hash.Sum(nil)), nil
}

func diffWorktreeFingerprints(start, end worktreeFingerprint) (headMoved bool, changed []string) {
	headMoved = start.Head != end.Head
	paths := make([]string, 0, len(start.Files)+len(end.Files))
	for path := range start.Files {
		paths = append(paths, path)
	}
	for path := range end.Files {
		if _, ok := start.Files[path]; !ok {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	for _, path := range paths {
		startValue, startOK := start.Files[path]
		endValue, endOK := end.Files[path]
		if startOK && endOK && (startValue == endValue || worktreeFingerprintsUncompared(startValue, endValue)) {
			continue
		}
		changed = append(changed, path)
	}
	return headMoved, changed
}

// unhashedWorktreePathCount counts paths present in both fingerprints whose
// content was not compared because either side holds the unhashed cap marker.
func unhashedWorktreePathCount(start, end worktreeFingerprint) int {
	count := 0
	for path, startValue := range start.Files {
		endValue, ok := end.Files[path]
		if ok && worktreeFingerprintsUncompared(startValue, endValue) {
			count++
		}
	}
	return count
}

func worktreeFingerprintsUncompared(startValue, endValue string) bool {
	return startValue == worktreeFingerprintUnhashed || endValue == worktreeFingerprintUnhashed
}
