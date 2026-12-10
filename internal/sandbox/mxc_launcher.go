package sandbox

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
	"github.com/luispabon/steiner/internal/fsatomic"
)

const (
	mxcLauncherName = "wxc-exec.exe"
	mxcHelperName   = "steiner.exe"

	mxcSourceEmbedded   = "embedded"
	mxcSourceExecutable = "executable"
	mxcSourceConfig     = "config"

	mxcProtectedDirMode  = 0o700
	mxcProtectedFileMode = 0o700

	// mxcStagingLockName lives directly under the held protected root and is
	// never pruned, so every cooperating session locks the same file.
	mxcStagingLockName    = ".staging.lock"
	mxcStagingLockTimeout = 30 * time.Second
)

// ErrSandboxIntegrity reports a launcher or helper that does not match its
// pinned size, digest, signature, path, or handle type. Callers must treat it
// as a hard startup error and never as platform absence.
var ErrSandboxIntegrity = errors.New("sandbox launch files failed integrity verification")

// errMXCLauncherNotFound reports that no launcher source exists. It is platform
// absence, not an integrity failure.
var errMXCLauncherNotFound = errors.New("MXC launcher not found (release builds embed it; set sandbox.windows_launcher_path)")

// heldFile is a protected file or directory held open for the session. Callers
// must use its Path rather than re-resolving the path.
type heldFile interface {
	Path() string
	Close() error
}

// heldReadableFile is a protected read-only file held open for the session. A
// platform implementation opens it with read sharing only and rejects reparse
// points and unexpected hard links. Digest and Authenticode verification use
// this same handle, so verification cannot be redirected after it starts.
type heldReadableFile interface {
	heldFile
	io.ReaderAt
	Size() int64
}

// mxcLaunchPins identifies the single launcher build every source must match.
// Zero values select the compiled-in pins; tests override them with small
// payloads.
type mxcLaunchPins struct {
	Version string
	SHA256  string
	Size    int64
}

// launcherDeps carries the platform operations the staging core cannot provide
// without Windows syscalls, plus test seams for the staging lock, creation
// boundary, pins, randomness, and atomic writes. The caller must validate every
// write grant against mxcProtectedDir(cacheDir) before calling
// resolveMXCLaunchFiles. When ProtectedDir is set, staging fails unless it is
// that exact path.
type launcherDeps struct {
	CacheDir        func() (string, error)
	ExecutablePath  func() (string, error)
	Embedded        func() []byte
	HoldDir         func(string) (heldFile, error)
	OpenHeld        func(string) (heldReadableFile, error)
	VerifySignature func(heldReadableFile) error

	ProtectedDir string
	Pins         mxcLaunchPins

	AcquireLock func(context.Context, string) (filelock.Handle, error)
	AfterCreate func(string)

	RandHex   func(int) (string, error)
	WriteFile func(string, []byte, os.FileMode) error
	Rename    func(string, string) error
	RemoveAll func(string) error
}

// mxcLaunchFiles is the verified launch context. Every returned path is backed
// by a held handle. Close releases the launcher, helper, and every held
// directory; the ownership pointer is shared across copies of the value. Do not
// close Launcher or Helper directly.
type mxcLaunchFiles struct {
	Dir, RunDir, LocksDir string
	Launcher, Helper      heldFile
	Source, Version       string

	own *launchOwnership
}

// launchOwnership closes every hold once, even through copies of
// mxcLaunchFiles, and records the first Close error.
type launchOwnership struct {
	once  sync.Once
	files []heldFile
	err   error
}

func (o *launchOwnership) add(files ...heldFile) {
	if o == nil {
		return
	}
	for _, file := range files {
		if file != nil {
			o.files = append(o.files, file)
		}
	}
}

func (o *launchOwnership) close() error {
	if o == nil {
		return nil
	}
	o.once.Do(func() {
		var errs []error
		for i := len(o.files) - 1; i >= 0; i-- {
			if err := o.files[i].Close(); err != nil {
				errs = append(errs, fmt.Errorf("close %s: %w", o.files[i].Path(), err))
			}
		}
		o.err = errors.Join(errs...)
	})
	return o.err
}

// Close closes the launcher, helper, and all held directory handles. It is
// idempotent and safe to call through a copy of the value.
func (f mxcLaunchFiles) Close() error {
	return f.own.close()
}

// mxcProtectedDir returns the protected MXC launch directory. It is pure and
// creates nothing; the caller validates every write grant against this exact
// path before staging begins.
func mxcProtectedDir(cacheDir string) string {
	return filepath.Join(cacheDir, "steiner", "mxc")
}

func (d launcherDeps) withDefaults() launcherDeps {
	if d.CacheDir == nil {
		d.CacheDir = os.UserCacheDir
	}
	if d.ExecutablePath == nil {
		d.ExecutablePath = resolvedExecutablePath
	}
	if d.Embedded == nil {
		d.Embedded = embeddedLauncher
	}
	if d.AcquireLock == nil {
		d.AcquireLock = acquireStagingLockFile
	}
	if d.RandHex == nil {
		d.RandHex = randomHex
	}
	if d.WriteFile == nil {
		d.WriteFile = fsatomic.WriteFile
	}
	if d.Rename == nil {
		d.Rename = os.Rename
	}
	if d.RemoveAll == nil {
		d.RemoveAll = os.RemoveAll
	}
	return d
}

func (d launcherDeps) pins() (mxcLaunchPins, error) {
	pins := d.Pins
	if pins.Version == "" {
		pins.Version = mxcVersion
	}
	if pins.SHA256 == "" {
		pins.SHA256 = mxcLauncherSHA256
	}
	if pins.Size == 0 {
		pins.Size = mxcLauncherSize
	}
	if pins.Size <= 0 {
		return mxcLaunchPins{}, errors.New("MXC launcher pin size must be positive")
	}
	if len(pins.SHA256) != 64 {
		return mxcLaunchPins{}, fmt.Errorf("MXC launcher pin sha256 %q is not 64 hex characters", pins.SHA256)
	}
	if _, err := hex.DecodeString(pins.SHA256); err != nil {
		return mxcLaunchPins{}, fmt.Errorf("MXC launcher pin sha256 %q: %w", pins.SHA256, err)
	}
	if filepath.Base(pins.Version) != pins.Version {
		return mxcLaunchPins{}, fmt.Errorf("MXC launcher pin version %q is not a path component", pins.Version)
	}
	return pins, nil
}

// resolveMXCLaunchFiles stages and holds the protected MXC launch files under
// mxcProtectedDir(d.CacheDir()). The caller validates every write grant against
// that exact path first; staging holds each path component before creating
// anything below it and fails on an existing reparse point or non-directory.
// A bounded cross-process lock serializes child creation and pruning, and any
// failure closes every hold opened so far.
func resolveMXCLaunchFiles(ctx context.Context, configPath string, d launcherDeps) (mxcLaunchFiles, error) {
	stager, err := newMXCStager(ctx, configPath, d)
	if err != nil {
		return mxcLaunchFiles{}, err
	}
	return stager.stage()
}

func newMXCStager(ctx context.Context, configPath string, d launcherDeps) (*mxcStager, error) {
	d = d.withDefaults()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("resolve MXC launch files: %w", err)
	}
	if d.HoldDir == nil || d.OpenHeld == nil || d.VerifySignature == nil {
		return nil, errors.New("resolve MXC launch files: hold, open and signature dependencies are required")
	}
	if configPath != "" {
		configPath = filepath.Clean(configPath)
		if !filepath.IsAbs(configPath) {
			return nil, fmt.Errorf("MXC launcher path %q is not absolute", configPath)
		}
	}
	pins, err := d.pins()
	if err != nil {
		return nil, err
	}
	cacheDir, err := d.CacheDir()
	if err != nil {
		return nil, fmt.Errorf("resolve user cache directory: %w", err)
	}
	cacheDir = filepath.Clean(cacheDir)
	if !filepath.IsAbs(cacheDir) {
		return nil, fmt.Errorf("user cache directory %q is not absolute", cacheDir)
	}
	dir := mxcProtectedDir(cacheDir)
	if d.ProtectedDir != "" && !samePath(dir, filepath.Clean(d.ProtectedDir)) {
		return nil, fmt.Errorf("protected MXC directory %q does not match the caller-validated path %q", dir, d.ProtectedDir)
	}
	return &mxcStager{
		ctx:        ctx,
		deps:       d,
		pins:       pins,
		dir:        dir,
		cacheDir:   cacheDir,
		configPath: configPath,
		own:        &launchOwnership{},
	}, nil
}

func (s *mxcStager) stage() (mxcLaunchFiles, error) {
	files, err := s.stageLocked()
	if err != nil {
		_ = s.own.close()
		return mxcLaunchFiles{}, err
	}
	return files, nil
}

func (s *mxcStager) stageLocked() (mxcLaunchFiles, error) {
	if err := s.holdProtectedChain(s.cacheDir); err != nil {
		return mxcLaunchFiles{}, err
	}
	lock, err := s.acquireStagingLock()
	if err != nil {
		return mxcLaunchFiles{}, err
	}
	files, stageErr := s.stageChildren()
	releaseErr := lock.Release()
	if stageErr != nil {
		if releaseErr != nil {
			return mxcLaunchFiles{}, errors.Join(stageErr, fmt.Errorf("release MXC staging lock: %w", releaseErr))
		}
		return mxcLaunchFiles{}, stageErr
	}
	if releaseErr != nil {
		return mxcLaunchFiles{}, fmt.Errorf("release MXC staging lock: %w", releaseErr)
	}
	return files, nil
}

func (s *mxcStager) stageChildren() (mxcLaunchFiles, error) {
	exePath, exeData, exeSum, err := s.helperSource()
	if err != nil {
		return mxcLaunchFiles{}, err
	}
	versionDir, source, launcher, err := s.stageLauncher(s.configPath, exePath)
	if err != nil {
		return mxcLaunchFiles{}, err
	}
	helperDir, helper, err := s.stageHelper(exeData, exeSum)
	if err != nil {
		return mxcLaunchFiles{}, err
	}
	runDir, locksDir, err := s.holdSessionDirs()
	if err != nil {
		return mxcLaunchFiles{}, err
	}
	if err := s.checkContext(); err != nil {
		return mxcLaunchFiles{}, err
	}
	s.prune(versionDir, helperDir, runDir)
	return mxcLaunchFiles{
		Dir:      s.dir,
		RunDir:   runDir,
		LocksDir: locksDir,
		Launcher: launcher,
		Helper:   helper,
		Source:   source.name,
		Version:  s.pins.Version,
		own:      s.own,
	}, nil
}

// acquireStagingLock takes the bounded cross-process staging lock on a stable
// file directly under the held protected root. An unsupported lock is a hard
// failure; no session may stage in an unlocked protected directory.
func (s *mxcStager) acquireStagingLock() (filelock.Handle, error) {
	ctx, cancel := context.WithTimeout(s.ctx, mxcStagingLockTimeout)
	defer cancel()
	path := filepath.Join(s.dir, mxcStagingLockName)
	lock, err := s.deps.AcquireLock(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("acquire MXC staging lock %q: %w", path, err)
	}
	if lock == nil {
		return nil, fmt.Errorf("acquire MXC staging lock %q: no lock returned", path)
	}
	if lock.Unsupported() {
		_ = lock.Release()
		return nil, fmt.Errorf("acquire MXC staging lock %q: %s", path, lock.Warning())
	}
	return lock, nil
}

type mxcStager struct {
	ctx        context.Context
	deps       launcherDeps
	pins       mxcLaunchPins
	dir        string
	cacheDir   string
	configPath string
	own        *launchOwnership
}

func (s *mxcStager) checkContext() error {
	if err := s.ctx.Err(); err != nil {
		return fmt.Errorf("resolve MXC launch files: %w", err)
	}
	return nil
}

func resolvedExecutablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
}

func acquireStagingLockFile(ctx context.Context, path string) (filelock.Handle, error) {
	return filelock.Acquire(ctx, path)
}
