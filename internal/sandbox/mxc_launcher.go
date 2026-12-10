package sandbox

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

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
// without Windows syscalls, plus test seams for pins, randomness, and atomic
// writes. The caller must validate every write grant against
// mxcProtectedDir(cacheDir) before calling resolveMXCLaunchFiles. When
// ProtectedDir is set, staging fails unless it is that exact path.
type launcherDeps struct {
	CacheDir        func() (string, error)
	ExecutablePath  func() (string, error)
	Embedded        func() []byte
	HoldDir         func(string) (heldFile, error)
	OpenHeld        func(string) (heldReadableFile, error)
	VerifySignature func(heldReadableFile) error

	ProtectedDir string
	Pins         mxcLaunchPins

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
// Any failure closes every hold opened so far.
func resolveMXCLaunchFiles(ctx context.Context, configPath string, d launcherDeps) (mxcLaunchFiles, error) {
	stager, err := newMXCStager(ctx, configPath, d)
	if err != nil {
		return mxcLaunchFiles{}, err
	}
	return stager.stage(configPath)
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
	return &mxcStager{ctx: ctx, deps: d, pins: pins, dir: dir, cacheDir: cacheDir, own: &launchOwnership{}}, nil
}

func (s *mxcStager) stage(configPath string) (mxcLaunchFiles, error) {
	files, err := s.stageFiles(configPath)
	if err != nil {
		_ = s.own.close()
		return mxcLaunchFiles{}, err
	}
	return files, nil
}

func (s *mxcStager) stageFiles(configPath string) (mxcLaunchFiles, error) {
	if err := s.holdProtectedChain(s.cacheDir); err != nil {
		return mxcLaunchFiles{}, err
	}
	exePath, exeData, exeSum, err := s.helperSource()
	if err != nil {
		return mxcLaunchFiles{}, err
	}
	versionDir, source, launcher, err := s.stageLauncher(configPath, exePath)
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

type mxcStager struct {
	ctx      context.Context
	deps     launcherDeps
	pins     mxcLaunchPins
	dir      string
	cacheDir string
	own      *launchOwnership
}

func (s *mxcStager) checkContext() error {
	if err := s.ctx.Err(); err != nil {
		return fmt.Errorf("resolve MXC launch files: %w", err)
	}
	return nil
}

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
			if err := ensureProtectedDir(path); err != nil {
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

// holdDir creates path when absent and keeps its handle for the session.
func (s *mxcStager) holdDir(path string) error {
	if err := s.checkContext(); err != nil {
		return err
	}
	if err := ensureProtectedDir(path); err != nil {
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
// existing symlink, junction, or non-directory before it is held.
func ensureProtectedDir(path string) error {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if mkdirErr := os.Mkdir(path, mxcProtectedDirMode); mkdirErr != nil && !errors.Is(mkdirErr, fs.ErrExist) {
			return fmt.Errorf("create protected directory %q: %w", path, mkdirErr)
		}
	case err != nil:
		return fmt.Errorf("inspect protected directory %q: %w", path, err)
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%w: protected path %q is a reparse point", ErrSandboxIntegrity, path)
	case !info.IsDir():
		return fmt.Errorf("%w: protected path %q is not a directory", ErrSandboxIntegrity, path)
	}
	return nil
}

// holdRunDir creates the per-session run directory under the held run parent.
// A name collision gets a fresh name instead of adopting a directory another
// process may have prepared.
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
		if err := s.holdDir(path); err != nil {
			return "", err
		}
		return path, nil
	}
	return "", errors.New("create MXC run directory: name collision")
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

// resolveLauncherSource returns the first genuinely present source. A source
// that exists but fails its pin is an integrity error; it never falls through
// to a later source or to an already-staged copy.
func (s *mxcStager) resolveLauncherSource(configPath, exePath string) (mxcLauncherSource, error) {
	if data := s.deps.Embedded(); len(data) > 0 {
		if err := s.verifyLauncherBytes("", data); err != nil {
			return mxcLauncherSource{}, err
		}
		return mxcLauncherSource{name: mxcSourceEmbedded, data: data}, nil
	}
	if exePath != "" {
		candidate := filepath.Join(filepath.Dir(exePath), mxcLauncherName)
		data, err := os.ReadFile(candidate)
		switch {
		case err == nil:
			if err := s.verifyLauncherBytes(candidate, data); err != nil {
				return mxcLauncherSource{}, err
			}
			return mxcLauncherSource{name: mxcSourceExecutable, data: data}, nil
		case !errors.Is(err, fs.ErrNotExist):
			return mxcLauncherSource{}, fmt.Errorf("%w: read MXC launcher at %s: %w", ErrSandboxIntegrity, candidate, err)
		}
	}
	if configPath != "" {
		data, err := os.ReadFile(configPath)
		switch {
		case err == nil:
			if err := s.verifyLauncherBytes(configPath, data); err != nil {
				return mxcLauncherSource{}, err
			}
			return mxcLauncherSource{name: mxcSourceConfig, data: data}, nil
		case !errors.Is(err, fs.ErrNotExist):
			return mxcLauncherSource{}, fmt.Errorf("%w: read MXC launcher at %s: %w", ErrSandboxIntegrity, configPath, err)
		}
	}
	return mxcLauncherSource{}, errMXCLauncherNotFound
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
			return s.launcherMismatch(file.Path(), err)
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
			return fmt.Errorf("%w: MXC helper at %s does not match the running executable: %w", ErrSandboxIntegrity, file.Path(), err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.own.add(held)
	return held, nil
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

// stageVerified reuses an existing staged file when it verifies through a held
// handle. Otherwise it writes through fsatomic, never in place, and verifies
// the new copy through its handle. A write that loses to a simultaneous
// creator adopts the other process's healthy copy.
func (s *mxcStager) stageVerified(path string, data []byte, verify func(heldReadableFile) error) (heldReadableFile, error) {
	if err := s.checkContext(); err != nil {
		return nil, err
	}
	held, err := s.openVerified(path, verify)
	if err != nil {
		return nil, err
	}
	if held != nil {
		return held, nil
	}
	if err := s.deps.WriteFile(path, data, mxcProtectedFileMode); err != nil {
		if held, openErr := s.openVerified(path, verify); openErr == nil && held != nil {
			return held, nil
		}
		return nil, fmt.Errorf("stage %s: %w", path, err)
	}
	held, err = s.deps.OpenHeld(path)
	if err != nil {
		return nil, fmt.Errorf("open staged file %s: %w", path, err)
	}
	if err := verify(held); err != nil {
		closeHeld(held)
		return nil, err
	}
	return held, nil
}

func (s *mxcStager) openVerified(path string, verify func(heldReadableFile) error) (heldReadableFile, error) {
	held, err := s.deps.OpenHeld(path)
	if errors.Is(err, fs.ErrNotExist) {
		if info, statErr := os.Lstat(path); statErr == nil && info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("%w: protected file %q is a reparse point", ErrSandboxIntegrity, path)
		}
		return nil, nil
	}
	if err != nil {
		// Never replace a path the platform handle layer refused. It may be a
		// reparse point or a hard link to a file outside the protected chain.
		return nil, fmt.Errorf("open protected file %s: %w", path, err)
	}
	if err := verify(held); err != nil {
		closeHeld(held)
		return nil, nil
	}
	return held, nil
}

func (s *mxcStager) verifyHeld(file heldReadableFile, size int64, want string) error {
	if got := file.Size(); got != size {
		return fmt.Errorf("size %d, want %d", got, size)
	}
	sum, err := hashHeldFile(file, size)
	if err != nil {
		return err
	}
	if !strings.EqualFold(sum, want) {
		return fmt.Errorf("sha256 %s, want %s", sum, want)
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

func (s *mxcStager) isVersionDirName(name string) bool {
	separator := strings.LastIndex(name, "-")
	if separator <= 0 {
		return false
	}
	prefix, hash := name[:separator], name[separator+1:]
	if len(hash) != 12 || !isHex(hash) {
		return false
	}
	return prefix == s.pins.Version || prefix == "custom"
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

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func resolvedExecutablePath() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(path)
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
