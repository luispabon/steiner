package sandbox

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// holdProtectedChain walks every component of the protected directory below
// the volume root. Each component is held before anything below it is created;
// ancestors above the protected root are released once their child is held,
// because only the protected chain is unwritable from inside the container.
func (s *mxcStager) holdProtectedChain(cacheDir string) error {
	dirComponents, err := absoluteComponents(s.dir)
	if err != nil {
		return fmt.Errorf("protected MXC directory: %w", err)
	}
	cacheComponents, err := absoluteComponents(cacheDir)
	if err != nil {
		return fmt.Errorf("user cache directory: %w", err)
	}
	if len(cacheComponents) > len(dirComponents) {
		return fmt.Errorf("protected MXC directory %q is not under user cache directory %q", s.dir, cacheDir)
	}
	for i, component := range cacheComponents {
		if !samePath(component, dirComponents[i]) {
			return fmt.Errorf("protected MXC directory %q is not under user cache directory %q", s.dir, cacheDir)
		}
	}

	createFrom := len(cacheComponents) - 1
	var parent heldFile
	for i, path := range dirComponents {
		if i >= createFrom {
			if _, err := ensureProtectedDir(path); err != nil {
				closeHeld(parent)
				return err
			}
		}
		held, err := s.deps.HoldDir(path)
		if err != nil {
			closeHeld(parent)
			return fmt.Errorf("hold protected path %q: %w", path, err)
		}
		closeHeld(parent)
		parent = held
	}
	if parent == nil {
		return errors.New("protected MXC directory has no components")
	}
	s.own.add(parent)
	return nil
}

// holdDir creates path when absent and keeps its handle for the session. A
// creation test seam runs between mkdir and hold so tests can interleave two
// sessions deterministically.
func (s *mxcStager) holdDir(path string) error {
	if err := s.checkContext(); err != nil {
		return err
	}
	created, err := ensureProtectedDir(path)
	if err != nil {
		return err
	}
	if created && s.deps.AfterCreate != nil {
		s.deps.AfterCreate(path)
	}
	return s.holdExistingDir(path)
}

// holdExistingDir opens and holds an existing directory. It never recreates a
// path, so an exclusive creation followed by a hold cannot silently adopt a
// replacement.
func (s *mxcStager) holdExistingDir(path string) error {
	if err := s.checkContext(); err != nil {
		return err
	}
	held, err := s.deps.HoldDir(path)
	if err != nil {
		return fmt.Errorf("hold protected directory %q: %w", path, err)
	}
	s.own.add(held)
	return nil
}

// ensureProtectedDir creates a missing directory with 0o700 and rejects an
// existing symlink, junction, or non-directory before it is held. It reports
// whether this call created the directory.
func ensureProtectedDir(path string) (bool, error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if mkdirErr := os.Mkdir(path, mxcProtectedDirMode); mkdirErr != nil {
			if errors.Is(mkdirErr, fs.ErrExist) {
				return false, nil
			}
			return false, fmt.Errorf("create protected directory %q: %w", path, mkdirErr)
		}
		return true, nil
	case err != nil:
		return false, fmt.Errorf("inspect protected directory %q: %w", path, err)
	case info.Mode()&fs.ModeSymlink != 0:
		return false, fmt.Errorf("%w: protected path %q is a reparse point", ErrSandboxIntegrity, path)
	case !info.IsDir():
		return false, fmt.Errorf("%w: protected path %q is not a directory", ErrSandboxIntegrity, path)
	}
	return false, nil
}

// holdRunDir creates the per-session run directory under the held run parent.
// A name collision gets a fresh name instead of adopting a directory another
// process may have prepared. After exclusive creation it only opens the path;
// a missing path is a failure, never a reason to recreate it.
func (s *mxcStager) holdRunDir() (string, error) {
	runParent := filepath.Join(s.dir, "run")
	if err := s.holdDir(runParent); err != nil {
		return "", err
	}
	for range 3 {
		if err := s.checkContext(); err != nil {
			return "", err
		}
		name, err := s.deps.RandHex(8)
		if err != nil {
			return "", fmt.Errorf("generate MXC run directory name: %w", err)
		}
		if _, err := hex.DecodeString(name); err != nil || len(name) != 16 {
			return "", fmt.Errorf("generate MXC run directory name: %q is not 16 hex characters", name)
		}
		path := filepath.Join(runParent, name)
		if err := os.Mkdir(path, mxcProtectedDirMode); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return "", fmt.Errorf("create MXC run directory %q: %w", path, err)
		}
		if s.deps.AfterCreate != nil {
			s.deps.AfterCreate(path)
		}
		if err := s.holdExistingDir(path); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", errors.New("create MXC run directory: name collision")
}

func (s *mxcStager) holdSessionDirs() (string, string, error) {
	runDir, err := s.holdRunDir()
	if err != nil {
		return "", "", err
	}
	locksDir := filepath.Join(s.dir, "locks")
	if err := s.holdDir(locksDir); err != nil {
		return "", "", err
	}
	return runDir, locksDir, nil
}

// prune removes stale helper, run, and version directories. It only renames a
// directory to a unique quarantine name first; a failed rename is skipped
// because a live process deliberately holds directories against deletion.
func (s *mxcStager) prune(versionDir, helperDir, runDir string) {
	s.pruneDirectories(s.dir, versionDir, s.isVersionDirName)
	s.pruneDirectories(filepath.Join(s.dir, "helper"), helperDir, hashDirName(12))
	s.pruneDirectories(filepath.Join(s.dir, "run"), runDir, hashDirName(16))
}

func (s *mxcStager) pruneDirectories(parent, keep string, match func(string) bool) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		// Pruning is best effort and never fails staging.
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || entry.Type()&fs.ModeSymlink != 0 {
			continue
		}
		name := entry.Name()
		if !match(name) {
			continue
		}
		path := filepath.Join(parent, name)
		if samePath(path, keep) {
			continue
		}
		suffix, err := s.deps.RandHex(8)
		if err != nil {
			continue
		}
		quarantine := path + ".prune-" + suffix
		if err := s.deps.Rename(path, quarantine); err != nil {
			continue
		}
		_ = s.deps.RemoveAll(quarantine)
	}
}

// isVersionDirName matches custom and any semver version directory. It does
// not prune arbitrary children of the protected root.
func (s *mxcStager) isVersionDirName(name string) bool {
	separator := strings.LastIndex(name, "-")
	if separator <= 0 {
		return false
	}
	prefix, hash := name[:separator], name[separator+1:]
	if len(hash) != 12 || !isHex(hash) {
		return false
	}
	return prefix == s.pins.Version || prefix == "custom" || isSemver(prefix)
}

func isSemver(value string) bool {
	core, _, _ := strings.Cut(value, "-")
	core = strings.TrimPrefix(core, "v")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return false
	}
	for _, part := range parts {
		if part == "" || !isDigits(part) {
			return false
		}
	}
	return true
}

func isDigits(value string) bool {
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return value != ""
}

func hashDirName(length int) func(string) bool {
	return func(name string) bool {
		return len(name) == length && isHex(name)
	}
}

func isHex(value string) bool {
	if value == "" {
		return false
	}
	for _, char := range value {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') && (char < 'A' || char > 'F') {
			return false
		}
	}
	return true
}

func versionDirName(pins mxcLaunchPins) string {
	return pins.Version + "-" + sha12(pins.SHA256)
}

func sha12(sum string) string {
	sum = strings.ToLower(sum)
	if len(sum) < 12 {
		return sum
	}
	return sum[:12]
}

func randomHex(length int) (string, error) {
	if length <= 0 {
		return "", errors.New("random hex length must be positive")
	}
	buffer := make([]byte, length)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}

func closeHeld(file heldFile) {
	if file != nil {
		// Transient ancestor holds are best effort; the retained chain reports
		// its own close errors through launchOwnership.
		_ = file.Close()
	}
}

// mxcHeldPathMatches reports whether the final path of a held handle names the
// object the caller spelled. longForm expands the expected path to its long
// spelling, because a handle reports long names while a caller may legitimately
// spell an existing directory with an 8.3 short name. Only the spelling is
// normalised: a reparse point or any other path that opens a different object
// still differs from the handle's own final path and is refused. A long form
// that cannot be read is an error, never a match.
func mxcHeldPathMatches(finalPath, expectedPath string, longForm func(string) (string, error)) (bool, error) {
	long, err := longForm(expectedPath)
	if err != nil {
		return false, err
	}
	return windowsPathKey(finalPath) == windowsPathKey(long), nil
}

func samePath(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// absoluteComponents returns every path component below the volume root in
// top-down order. A volume root itself has no components.
func absoluteComponents(path string) ([]string, error) {
	clean := filepath.Clean(path)
	if !filepath.IsAbs(clean) {
		return nil, fmt.Errorf("path %q is not absolute", path)
	}
	volume := filepath.VolumeName(clean)
	root := volume + string(filepath.Separator)
	rest := strings.TrimPrefix(clean, root)
	if rest == "" {
		return nil, fmt.Errorf("path %q is a volume root", path)
	}
	components := make([]string, 0, strings.Count(rest, string(filepath.Separator))+1)
	current := root
	for _, component := range strings.Split(rest, string(filepath.Separator)) {
		if component == "" {
			continue
		}
		current = filepath.Join(current, component)
		components = append(components, current)
	}
	return components, nil
}
