package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// errStagedDigest marks a cached size or digest mismatch. That is the only
// cached-file failure that may be repaired from independently pinned source;
// read failures, signature failures, and refused handles stay terminal.
var errStagedDigest = errors.New("staged file digest mismatch")

// stagedVerifyError marks a digest mismatch as repairable while preserving the
// integrity cause through Unwrap.
type stagedVerifyError struct {
	err error
}

func (e *stagedVerifyError) Error() string { return e.err.Error() }
func (e *stagedVerifyError) Unwrap() error { return e.err }

func markRepairable(err error) error { return &stagedVerifyError{err: err} }

func isRepairable(err error) bool {
	var target *stagedVerifyError
	return errors.As(err, &target)
}

func (s *mxcStager) helperSource() (string, []byte, string, error) {
	if err := s.checkContext(); err != nil {
		return "", nil, "", err
	}
	exePath, err := s.deps.ExecutablePath()
	if err != nil {
		return "", nil, "", fmt.Errorf("resolve running executable: %w", err)
	}
	exePath = filepath.Clean(exePath)
	if !filepath.IsAbs(exePath) {
		return "", nil, "", fmt.Errorf("running executable %q is not absolute", exePath)
	}
	data, err := os.ReadFile(exePath)
	if err != nil {
		return "", nil, "", fmt.Errorf("read running executable %q: %w", exePath, err)
	}
	return exePath, data, sha256Hex(data), nil
}

type mxcLauncherSource struct {
	name string
	data []byte
}

// resolveLauncherSource returns the first genuinely present source. A present
// source that fails its pin is an integrity error; it never falls through to a
// later source or to an already-staged copy. A non-nil empty embedded payload
// is malformed input, not a disabled embed.
func (s *mxcStager) resolveLauncherSource(configPath, exePath string) (mxcLauncherSource, error) {
	if embedded := s.deps.Embedded(); embedded != nil {
		if len(embedded) == 0 {
			return mxcLauncherSource{}, s.launcherMismatch("", errors.New("embedded launcher payload is empty"))
		}
		if err := s.verifyLauncherBytes("", embedded); err != nil {
			return mxcLauncherSource{}, err
		}
		return mxcLauncherSource{name: mxcSourceEmbedded, data: embedded}, nil
	}
	if exePath != "" {
		candidate := filepath.Join(filepath.Dir(exePath), mxcLauncherName)
		data, present, err := s.readLauncherSource(candidate)
		if err != nil {
			return mxcLauncherSource{}, err
		}
		if present {
			if err := s.verifyLauncherBytes(candidate, data); err != nil {
				return mxcLauncherSource{}, err
			}
			return mxcLauncherSource{name: mxcSourceExecutable, data: data}, nil
		}
	}
	if configPath != "" {
		data, present, err := s.readLauncherSource(configPath)
		if err != nil {
			return mxcLauncherSource{}, err
		}
		if present {
			if err := s.verifyLauncherBytes(configPath, data); err != nil {
				return mxcLauncherSource{}, err
			}
			return mxcLauncherSource{name: mxcSourceConfig, data: data}, nil
		}
	}
	return mxcLauncherSource{}, errMXCLauncherNotFound
}

func (s *mxcStager) readLauncherSource(path string) ([]byte, bool, error) {
	absent, err := sourceAbsent(path)
	if err != nil {
		return nil, false, err
	}
	if absent {
		return nil, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false, fmt.Errorf("%w: read MXC launcher at %s: %w", ErrSandboxIntegrity, path, err)
	}
	return data, true, nil
}

// sourceAbsent reports true only when path and every component needed to reach
// it are genuinely absent. A dangling symlink at the leaf or in an ancestor is
// a present malformed source, not absence.
func sourceAbsent(path string) (bool, error) {
	if _, err := os.Lstat(path); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("inspect MXC launcher source %s: %w", path, err)
	}
	components, err := absoluteComponents(path)
	if err != nil {
		return false, fmt.Errorf("inspect MXC launcher source %s: %w", path, err)
	}
	for _, component := range components {
		info, statErr := os.Lstat(component)
		if errors.Is(statErr, fs.ErrNotExist) {
			return true, nil
		}
		if statErr != nil {
			return false, fmt.Errorf("inspect MXC launcher source path %s: %w", component, statErr)
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		if _, evalErr := filepath.EvalSymlinks(component); evalErr != nil {
			return false, fmt.Errorf("%w: MXC launcher source path %s is a dangling reparse point: %w", ErrSandboxIntegrity, component, evalErr)
		}
	}
	return true, nil
}

func (s *mxcStager) verifyLauncherBytes(path string, data []byte) error {
	sum := sha256Hex(data)
	if int64(len(data)) != s.pins.Size || !strings.EqualFold(sum, s.pins.SHA256) {
		return s.launcherMismatch(path, fmt.Errorf("size %d, sha256 %s", len(data), sum))
	}
	return nil
}

func (s *mxcStager) launcherMismatch(path string, cause error) error {
	target := "embedded MXC launcher"
	if path != "" {
		target = "MXC launcher at " + path
	}
	return fmt.Errorf("%w: %s does not match the pinned v%s build (%w)", ErrSandboxIntegrity, target, s.pins.Version, cause)
}

func (s *mxcStager) stageLauncher(configPath, exePath string) (string, mxcLauncherSource, heldReadableFile, error) {
	versionDir := filepath.Join(s.dir, versionDirName(s.pins))
	if err := s.holdDir(versionDir); err != nil {
		return "", mxcLauncherSource{}, nil, err
	}
	source, err := s.resolveLauncherSource(configPath, exePath)
	if err != nil {
		return "", mxcLauncherSource{}, nil, err
	}
	held, err := s.stageLauncherFile(versionDir, source)
	if err != nil {
		return "", mxcLauncherSource{}, nil, err
	}
	return versionDir, source, held, nil
}

func (s *mxcStager) stageLauncherFile(versionDir string, source mxcLauncherSource) (heldReadableFile, error) {
	path := filepath.Join(versionDir, mxcLauncherName)
	held, err := s.stageVerified(path, source.data, func(file heldReadableFile) error {
		if err := s.verifyHeld(file, s.pins.Size, s.pins.SHA256); err != nil {
			wrapped := s.launcherMismatch(file.Path(), err)
			if errors.Is(err, errStagedDigest) {
				return markRepairable(wrapped)
			}
			return wrapped
		}
		if err := s.deps.VerifySignature(file); err != nil {
			return s.launcherMismatch(file.Path(), fmt.Errorf("signature: %w", err))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.own.add(held)
	return held, nil
}

func (s *mxcStager) stageHelper(data []byte, sum string) (string, heldReadableFile, error) {
	parent := filepath.Join(s.dir, "helper")
	if err := s.holdDir(parent); err != nil {
		return "", nil, err
	}
	helperDir := filepath.Join(parent, sha12(sum))
	if err := s.holdDir(helperDir); err != nil {
		return "", nil, err
	}
	held, err := s.stageHelperFile(helperDir, data, sum)
	if err != nil {
		return "", nil, err
	}
	return helperDir, held, nil
}

func (s *mxcStager) stageHelperFile(helperDir string, data []byte, sum string) (heldReadableFile, error) {
	path := filepath.Join(helperDir, mxcHelperName)
	size := int64(len(data))
	held, err := s.stageVerified(path, data, func(file heldReadableFile) error {
		if err := s.verifyHeld(file, size, sum); err != nil {
			wrapped := fmt.Errorf("%w: MXC helper at %s does not match the running executable: %w", ErrSandboxIntegrity, file.Path(), err)
			if errors.Is(err, errStagedDigest) {
				return markRepairable(wrapped)
			}
			return wrapped
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.own.add(held)
	return held, nil
}

// stageVerified reuses an existing staged file when it verifies through a held
// handle. A digest or size mismatch is repaired once from source and
// reverified. A refused handle, read failure, or signature failure is terminal
// and is never treated as a missing cache entry.
func (s *mxcStager) stageVerified(path string, data []byte, verify func(heldReadableFile) error) (heldReadableFile, error) {
	if err := s.checkContext(); err != nil {
		return nil, err
	}
	held, err := s.deps.OpenHeld(path)
	switch {
	case err == nil:
		verifyErr := verify(held)
		if verifyErr == nil {
			return held, nil
		}
		closeHeld(held)
		if !isRepairable(verifyErr) {
			return nil, verifyErr
		}
		return s.repairStaged(path, data, verify, verifyErr)
	case errors.Is(err, ErrSandboxIntegrity):
		// Integrity classification wins over a simultaneous fs.ErrNotExist so a
		// refused or malformed handle is never treated as a missing cache entry.
		return nil, fmt.Errorf("open protected file %s: %w", path, err)
	case errors.Is(err, fs.ErrNotExist):
		info, statErr := os.Lstat(path)
		if statErr == nil && info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: protected file %q is a reparse point", ErrSandboxIntegrity, path)
		}
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return nil, fmt.Errorf("inspect protected file %s: %w", path, statErr)
		}
		if writeErr := s.deps.WriteFile(path, data, mxcProtectedFileMode); writeErr != nil {
			retryHeld, retryErr := s.openAndVerify(path, verify)
			if retryErr == nil {
				return retryHeld, nil
			}
			if errors.Is(retryErr, ErrSandboxIntegrity) {
				return nil, errors.Join(fmt.Errorf("stage %s: %w", path, writeErr), retryErr)
			}
			if errors.Is(retryErr, fs.ErrNotExist) {
				return nil, fmt.Errorf("stage %s: %w", path, writeErr)
			}
			return nil, errors.Join(fmt.Errorf("stage %s: %w", path, writeErr), retryErr)
		}
		return s.openAfterWrite(path, verify)
	default:
		// Never replace a path the platform handle layer refused. It may be a
		// reparse point or a hard link to a file outside the protected chain.
		return nil, fmt.Errorf("open protected file %s: %w", path, err)
	}
}

func (s *mxcStager) repairStaged(path string, data []byte, verify func(heldReadableFile) error, cause error) (heldReadableFile, error) {
	if err := s.deps.WriteFile(path, data, mxcProtectedFileMode); err != nil {
		return nil, errors.Join(cause, fmt.Errorf("repair staged file %s: %w", path, err))
	}
	held, err := s.openAfterWrite(path, verify)
	if err != nil {
		return nil, errors.Join(cause, err)
	}
	return held, nil
}

func (s *mxcStager) openAfterWrite(path string, verify func(heldReadableFile) error) (heldReadableFile, error) {
	held, err := s.deps.OpenHeld(path)
	if err != nil {
		return nil, fmt.Errorf("open staged file %s: %w", path, err)
	}
	if err := verify(held); err != nil {
		closeHeld(held)
		return nil, fmt.Errorf("reverify staged file %s: %w", path, err)
	}
	return held, nil
}

func (s *mxcStager) openAndVerify(path string, verify func(heldReadableFile) error) (heldReadableFile, error) {
	held, err := s.deps.OpenHeld(path)
	if err != nil {
		return nil, err
	}
	if err := verify(held); err != nil {
		closeHeld(held)
		return nil, err
	}
	return held, nil
}

func (s *mxcStager) verifyHeld(file heldReadableFile, size int64, want string) error {
	if got := file.Size(); got != size {
		return fmt.Errorf("%w: size %d, want %d", errStagedDigest, got, size)
	}
	sum, err := hashHeldFile(file, size)
	if err != nil {
		return err
	}
	if !strings.EqualFold(sum, want) {
		return fmt.Errorf("%w: sha256 %s, want %s", errStagedDigest, sum, want)
	}
	return nil
}

func hashHeldFile(file heldReadableFile, size int64) (string, error) {
	hasher := sha256.New()
	buffer := make([]byte, 64*1024)
	written, err := io.CopyBuffer(hasher, io.NewSectionReader(file, 0, size), buffer)
	if err != nil {
		return "", fmt.Errorf("read protected file: %w", err)
	}
	if written != size {
		return "", fmt.Errorf("read %d of %d bytes", written, size)
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
