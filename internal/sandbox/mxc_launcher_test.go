package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/filelock"
	"github.com/luispabon/steiner/internal/fsatomic"
)

type testHeldFile struct {
	mu       sync.Mutex
	path     string
	closed   int
	closeErr error
}

func (h *testHeldFile) Path() string { return h.path }

func (h *testHeldFile) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed++
	return h.closeErr
}

func (h *testHeldFile) closeCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.closed
}

type testHeldReadable struct {
	file    *os.File
	path    string
	size    int64
	closed  int
	readErr error
}

func (h *testHeldReadable) Path() string { return h.path }

func (h *testHeldReadable) ReadAt(p []byte, off int64) (int, error) {
	if h.readErr != nil {
		return 0, h.readErr
	}
	return h.file.ReadAt(p, off)
}

func (h *testHeldReadable) Size() int64 { return h.size }

func (h *testHeldReadable) Close() error {
	h.closed++
	return h.file.Close()
}

type launcherFixture struct {
	t       *testing.T
	root    string
	cache   string
	exe     string
	exeData []byte

	launcherData []byte
	pins         mxcLaunchPins
	embedded     []byte

	deps launcherDeps

	mu             sync.Mutex
	randQueue      []string
	randCounter    int
	randErr        error
	events         []string
	dirHolds       []*testHeldFile
	fileHolds      []*testHeldReadable
	removeCalls    []string
	signatureErr   error
	holdErr        map[string]error
	openErr        map[string]error
	readErr        map[string]error
	renameErr      map[string]error
	writeFile      func(string, []byte, os.FileMode) error
	embeddedCalled int
}

func newLauncherFixture(t *testing.T) *launcherFixture {
	t.Helper()
	root := t.TempDir()
	fixture := &launcherFixture{
		t:            t,
		root:         root,
		cache:        filepath.Join(root, "cache"),
		exe:          filepath.Join(root, "bin", "steiner.exe"),
		exeData:      []byte("fake running steiner executable"),
		launcherData: []byte("pinned wxc-exec launcher payload"),
		holdErr:      map[string]error{},
		openErr:      map[string]error{},
		readErr:      map[string]error{},
		renameErr:    map[string]error{},
	}
	if err := os.MkdirAll(fixture.cache, 0o700); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(fixture.exe), 0o700); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(fixture.exe, fixture.exeData, 0o700); err != nil {
		t.Fatalf("write fake executable: %v", err)
	}
	fixture.pins = pinsFor(fixture.launcherData)
	fixture.deps = launcherDeps{
		CacheDir:       func() (string, error) { return fixture.cache, nil },
		ExecutablePath: func() (string, error) { return fixture.exe, nil },
		Embedded: func() []byte {
			fixture.mu.Lock()
			defer fixture.mu.Unlock()
			fixture.embeddedCalled++
			return fixture.embedded
		},
		HoldDir:         fixture.holdDir,
		OpenHeld:        fixture.openHeld,
		VerifySignature: fixture.verifySignature,
		Pins:            fixture.pins,
		RandHex:         fixture.randHex,
		Rename:          fixture.rename,
		RemoveAll:       fixture.removeAll,
		WriteFile:       fixture.write,
	}
	return fixture
}

func pinsFor(data []byte) mxcLaunchPins {
	sum := sha256.Sum256(data)
	return mxcLaunchPins{Version: "1.2.0", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
}

type testStagingLock struct {
	mu          sync.Mutex
	released    bool
	onRelease   func()
	releaseErr  error
	unsupported bool
	warning     string
}

func (l *testStagingLock) Release() error {
	l.mu.Lock()
	if l.released {
		l.mu.Unlock()
		return nil
	}
	l.released = true
	onRelease, releaseErr := l.onRelease, l.releaseErr
	l.mu.Unlock()
	if onRelease != nil {
		onRelease()
	}
	return releaseErr
}

func (l *testStagingLock) Unsupported() bool { return l.unsupported }
func (l *testStagingLock) Warning() string   { return l.warning }

func serialLockAcquirer(sem chan struct{}) func(context.Context, string) (filelock.Handle, error) {
	return func(ctx context.Context, _ string) (filelock.Handle, error) {
		select {
		case sem <- struct{}{}:
			return &testStagingLock{onRelease: func() { <-sem }}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

func (f *launcherFixture) addEvent(event string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.events = append(f.events, event)
}

func (f *launcherFixture) holdDir(path string) (heldFile, error) {
	f.addEvent("hold " + path)
	if err := f.holdErr[path]; err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: reparse point %s", ErrSandboxIntegrity, path)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%w: not a directory %s", ErrSandboxIntegrity, path)
	}
	held := &testHeldFile{path: path}
	f.mu.Lock()
	f.dirHolds = append(f.dirHolds, held)
	f.mu.Unlock()
	return held, nil
}

func (f *launcherFixture) openHeld(path string) (heldReadableFile, error) {
	f.addEvent("open " + path)
	if err := f.openErr[path]; err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("%w: reparse point %s", ErrSandboxIntegrity, path)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	held := &testHeldReadable{file: file, path: path, size: info.Size(), readErr: f.readErr[path]}
	f.mu.Lock()
	f.fileHolds = append(f.fileHolds, held)
	f.mu.Unlock()
	return held, nil
}

func (f *launcherFixture) verifySignature(file heldReadableFile) error {
	f.addEvent("signature " + file.Path())
	return f.signatureErr
}

func (f *launcherFixture) randHex(length int) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.randErr != nil {
		return "", f.randErr
	}
	if len(f.randQueue) > 0 {
		value := f.randQueue[0]
		f.randQueue = f.randQueue[1:]
		return value, nil
	}
	f.randCounter++
	return fmt.Sprintf("%0*x", length*2, f.randCounter), nil
}

func (f *launcherFixture) write(path string, data []byte, mode os.FileMode) error {
	f.addEvent("write " + path)
	if f.writeFile != nil {
		return f.writeFile(path, data, mode)
	}
	return fsatomic.WriteFile(path, data, mode)
}

func (f *launcherFixture) rename(oldpath, newpath string) error {
	f.addEvent("rename " + oldpath)
	if err := f.renameErr[oldpath]; err != nil {
		return err
	}
	return os.Rename(oldpath, newpath)
}

func (f *launcherFixture) removeAll(path string) error {
	f.addEvent("remove " + path)
	f.mu.Lock()
	f.removeCalls = append(f.removeCalls, path)
	f.mu.Unlock()
	return os.RemoveAll(path)
}

func (f *launcherFixture) protectedDir() string {
	return mxcProtectedDir(f.cache)
}

func (f *launcherFixture) launcherPath() string {
	return filepath.Join(f.protectedDir(), versionDirName(f.pins), mxcLauncherName)
}

func (f *launcherFixture) helperPath(data []byte) string {
	return filepath.Join(f.protectedDir(), "helper", sha12(sha256Hex(data)), mxcHelperName)
}

func (f *launcherFixture) resolve(configPath string, deps launcherDeps) (mxcLaunchFiles, error) {
	f.t.Helper()
	return resolveMXCLaunchFiles(context.Background(), configPath, deps)
}

func (f *launcherFixture) assertAllHoldsClosed() {
	f.t.Helper()
	f.mu.Lock()
	dirs := append([]*testHeldFile(nil), f.dirHolds...)
	files := append([]*testHeldReadable(nil), f.fileHolds...)
	f.mu.Unlock()
	for _, held := range dirs {
		if got := held.closeCount(); got != 1 {
			f.t.Errorf("directory hold %s closed %d times, want 1", held.Path(), got)
		}
	}
	for _, held := range files {
		if held.closed != 1 {
			f.t.Errorf("file hold %s closed %d times, want 1", held.Path(), held.closed)
		}
	}
}

func (f *launcherFixture) eventIndex(prefix string) int {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, event := range f.events {
		if strings.HasPrefix(event, prefix) {
			return i
		}
	}
	return -1
}

func (f *launcherFixture) writeLauncherBesideExecutable(data []byte) {
	f.t.Helper()
	path := filepath.Join(filepath.Dir(f.exe), mxcLauncherName)
	if err := os.WriteFile(path, data, 0o700); err != nil {
		f.t.Fatalf("write adjacent launcher: %v", err)
	}
}

func TestMXCLauncherResolveSources(t *testing.T) {
	configData := []byte("configured pinned wxc-exec launcher")
	tests := []struct {
		name         string
		setup        func(*launcherFixture) string
		wantSource   string
		wantLauncher []byte
		wantErr      error
	}{
		{
			name: "embedded",
			setup: func(f *launcherFixture) string {
				f.embedded = f.launcherData
				return ""
			},
			wantSource:   mxcSourceEmbedded,
			wantLauncher: nil,
		},
		{
			name: "beside executable",
			setup: func(f *launcherFixture) string {
				f.writeLauncherBesideExecutable(f.launcherData)
				return ""
			},
			wantSource: mxcSourceExecutable,
		},
		{
			name: "configured path",
			setup: func(f *launcherFixture) string {
				f.pins = pinsFor(configData)
				f.deps.Pins = f.pins
				path := filepath.Join(f.root, "custom", "wxc-exec.exe")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					f.t.Fatalf("mkdir custom: %v", err)
				}
				if err := os.WriteFile(path, configData, 0o700); err != nil {
					f.t.Fatalf("write configured launcher: %v", err)
				}
				return path
			},
			wantSource:   mxcSourceConfig,
			wantLauncher: configData,
		},
		{
			name:    "not found",
			setup:   func(*launcherFixture) string { return "" },
			wantErr: errMXCLauncherNotFound,
		},
		{
			name: "missing configured path is absence",
			setup: func(f *launcherFixture) string {
				return filepath.Join(f.root, "missing", "wxc-exec.exe")
			},
			wantErr: errMXCLauncherNotFound,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newLauncherFixture(t)
			configPath := tt.setup(fixture)
			files, err := fixture.resolve(configPath, fixture.deps)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("resolve error = %v, want %v", err, tt.wantErr)
				}
				fixture.assertAllHoldsClosed()
				return
			}
			if err != nil {
				t.Fatalf("resolve: %v", err)
			}
			defer closeLaunchFiles(t, files)

			if files.Dir != fixture.protectedDir() {
				t.Errorf("Dir = %q, want %q", files.Dir, fixture.protectedDir())
			}
			if files.Source != tt.wantSource {
				t.Errorf("Source = %q, want %q", files.Source, tt.wantSource)
			}
			if files.Version != fixture.pins.Version {
				t.Errorf("Version = %q, want %q", files.Version, fixture.pins.Version)
			}
			if files.LocksDir != filepath.Join(fixture.protectedDir(), "locks") {
				t.Errorf("LocksDir = %q", files.LocksDir)
			}
			if filepath.Dir(files.RunDir) != filepath.Join(fixture.protectedDir(), "run") || len(filepath.Base(files.RunDir)) != 16 {
				t.Errorf("RunDir = %q", files.RunDir)
			}
			assertFileContent(t, files.Launcher.Path(), wantLauncherOr(tt.wantLauncher, fixture.launcherData))
			assertFileContent(t, files.Helper.Path(), fixture.exeData)
			assertDirExists(t, files.Dir)
			assertDirExists(t, files.RunDir)
			assertDirExists(t, files.LocksDir)
		})
	}
}

func wantLauncherOr(want, fallback []byte) []byte {
	if want != nil {
		return want
	}
	return fallback
}

func TestMXCProtectedResolveCreatesMissingCacheDir(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	if err := os.RemoveAll(fixture.cache); err != nil {
		t.Fatalf("remove cache dir: %v", err)
	}
	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)
	info, err := os.Stat(fixture.cache)
	if err != nil {
		t.Fatalf("stat created cache dir: %v", err)
	}
	// Windows has no Unix permission bits to assert.
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("cache dir mode = %o, want 700", info.Mode().Perm())
	}
}

func closeLaunchFiles(t *testing.T, files mxcLaunchFiles) {
	t.Helper()
	if err := files.Close(); err != nil {
		t.Errorf("close launch files: %v", err)
	}
}

func assertFileContent(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if string(got) != string(want) {
		t.Errorf("content of %s = %q, want %q", path, got, want)
	}
}

func assertDirExists(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		t.Fatalf("expected directory %s: %v", path, err)
	}
}

func TestMXCProtectedDirIsPure(t *testing.T) {
	cache := filepath.Join(t.TempDir(), "cache")
	want := filepath.Join(cache, "steiner", "mxc")
	if got := mxcProtectedDir(cache); got != want {
		t.Errorf("mxcProtectedDir = %q, want %q", got, want)
	}
	if got := mxcProtectedDir(cache + string(filepath.Separator)); got != want {
		t.Errorf("mxcProtectedDir with separator = %q, want %q", got, want)
	}
	if _, err := os.Stat(want); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("mxcProtectedDir created %s: %v", want, err)
	}
}

// TestMXCHeldPathMatchesNormalisesShortNames pins the held-handle comparison:
// the 8.3 spelling of the held object passes because the expected path is
// expanded first, while a path that expands to a different object, or one whose
// long form cannot be read at all, never passes.
func TestMXCHeldPathMatchesNormalisesShortNames(t *testing.T) {
	const held = `C:\Users\runneradmin\AppData\Local\steiner\mxc`
	longForm := func(path string) (string, error) {
		switch path {
		case `C:\Users\RUNNER~1\AppData\Local\steiner\mxc`:
			return held, nil
		case `C:\Users\RUNNER~1\AppData\Local\adjacent`:
			return `C:\Users\runneradmin\AppData\Local\adjacent`, nil
		case `C:\Users\RUNNER~1\AppData\Local\steiner\mxc\run`:
			return `C:\Users\runneradmin\AppData\Local\steiner\mxc\run`, nil
		}
		if strings.Contains(path, "~") {
			return "", fmt.Errorf("no long name for %q", path)
		}
		return path, nil
	}
	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "long spelling", path: held, want: true},
		{name: "8.3 short spelling", path: `C:\Users\RUNNER~1\AppData\Local\steiner\mxc`, want: true},
		{name: "different object", path: `C:\Users\RUNNER~1\AppData\Local\adjacent`, want: false},
		{name: "child of the held path", path: `C:\Users\RUNNER~1\AppData\Local\steiner\mxc\run`, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mxcHeldPathMatches(held, tc.path, longForm)
			if err != nil {
				t.Fatalf("mxcHeldPathMatches(%q): %v", tc.path, err)
			}
			if got != tc.want {
				t.Errorf("mxcHeldPathMatches(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
	t.Run("case and separator spelling", func(t *testing.T) {
		identity := func(path string) (string, error) { return path, nil }
		got, err := mxcHeldPathMatches(`C:\Users\runneradmin\x`, `c:/users/RUNNERADMIN/x`, identity)
		if err != nil {
			t.Fatalf("mxcHeldPathMatches: %v", err)
		}
		if !got {
			t.Error("a case and separator respelling of the held path did not match")
		}
	})
	t.Run("unreadable long form", func(t *testing.T) {
		got, err := mxcHeldPathMatches(held, `C:\Users\RUNNER~9\mxc`, longForm)
		if err == nil {
			t.Fatal("an unreadable long form returned no error")
		}
		if got {
			t.Error("an unreadable long form matched the held path")
		}
	})
}

func TestMXCProtectedResolveRequiresCallerBase(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	fixture.deps.ProtectedDir = filepath.Join(fixture.root, "other", "mxc")
	_, err := fixture.resolve("", fixture.deps)
	if err == nil || !strings.Contains(err.Error(), "does not match the caller-validated path") {
		t.Fatalf("resolve error = %v, want caller base mismatch", err)
	}
	if _, statErr := os.Stat(filepath.Join(fixture.cache, "steiner")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("staging created a directory before the base check: %v", statErr)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCProtectedRejectsReparsePaths(t *testing.T) {
	t.Run("ancestor symlink", func(t *testing.T) {
		fixture := newLauncherFixture(t)
		fixture.embedded = fixture.launcherData
		victim := filepath.Join(fixture.root, "victim")
		if err := os.Mkdir(victim, 0o700); err != nil {
			t.Fatalf("mkdir victim: %v", err)
		}
		mustSymlink(t, victim, filepath.Join(fixture.cache, "steiner"))

		_, err := fixture.resolve("", fixture.deps)
		if !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
		}
		if _, statErr := os.Stat(filepath.Join(victim, "mxc")); !errors.Is(statErr, fs.ErrNotExist) {
			t.Errorf("staging followed the symlink and created %s", filepath.Join(victim, "mxc"))
		}
		fixture.assertAllHoldsClosed()
	})

	t.Run("held handle final path mismatch", func(t *testing.T) {
		fixture := newLauncherFixture(t)
		fixture.embedded = fixture.launcherData
		fixture.holdErr[fixture.protectedDir()] = fmt.Errorf("%w: final path mismatch", ErrSandboxIntegrity)

		_, err := fixture.resolve("", fixture.deps)
		if !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
		}
		fixture.assertAllHoldsClosed()
	})

	t.Run("staged launcher symlink", func(t *testing.T) {
		fixture := newLauncherFixture(t)
		fixture.embedded = fixture.launcherData
		files, err := fixture.resolve("", fixture.deps)
		if err != nil {
			t.Fatalf("first resolve: %v", err)
		}
		launcherPath := files.Launcher.Path()
		if err := files.Close(); err != nil {
			t.Fatalf("close first context: %v", err)
		}
		if err := os.Remove(launcherPath); err != nil {
			t.Fatalf("remove launcher: %v", err)
		}
		victim := filepath.Join(fixture.root, "victim.exe")
		victimData := []byte("untouched victim")
		if err := os.WriteFile(victim, victimData, 0o600); err != nil {
			t.Fatalf("write victim: %v", err)
		}
		mustSymlink(t, victim, launcherPath)

		_, err = fixture.resolve("", fixture.deps)
		if !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("second resolve error = %v, want ErrSandboxIntegrity", err)
		}
		assertFileContent(t, victim, victimData)
		if info, statErr := os.Lstat(launcherPath); statErr != nil || info.Mode()&fs.ModeSymlink == 0 {
			t.Errorf("staging replaced or followed the launcher symlink: %v", statErr)
		}
		fixture.assertAllHoldsClosed()
	})

	t.Run("open rejects unexpected hard link", func(t *testing.T) {
		fixture := newLauncherFixture(t)
		fixture.embedded = fixture.launcherData
		fixture.openErr[fixture.launcherPath()] = fmt.Errorf("%w: unexpected hard link", ErrSandboxIntegrity)

		_, err := fixture.resolve("", fixture.deps)
		if !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
		}
		fixture.assertAllHoldsClosed()
	})
}

func TestMXCLauncherRejectsBadHigherPrioritySource(t *testing.T) {
	tests := []struct {
		name   string
		setup  func(*launcherFixture) string
		wantIn string
	}{
		{
			name: "embedded",
			setup: func(f *launcherFixture) string {
				f.embedded = []byte("wrong embedded launcher payload")
				return ""
			},
			wantIn: "embedded MXC launcher",
		},
		{
			name: "beside executable",
			setup: func(f *launcherFixture) string {
				f.embedded = nil
				return ""
			},
			wantIn: "MXC launcher at",
		},
		{
			name: "configured path",
			setup: func(f *launcherFixture) string {
				f.embedded = nil
				path := filepath.Join(f.root, "custom", "wxc-exec.exe")
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					f.t.Fatalf("mkdir custom: %v", err)
				}
				if err := os.WriteFile(path, []byte("wrong configured launcher payload"), 0o700); err != nil {
					f.t.Fatalf("write configured launcher: %v", err)
				}
				return path
			},
			wantIn: "MXC launcher at",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newLauncherFixture(t)
			fixture.embedded = fixture.launcherData
			first, err := fixture.resolve("", fixture.deps)
			if err != nil {
				t.Fatalf("prime cache: %v", err)
			}
			cachedPath := first.Launcher.Path()
			if err := first.Close(); err != nil {
				t.Fatalf("close primed context: %v", err)
			}

			configPath := tt.setup(fixture)
			if tt.name == "beside executable" {
				fixture.writeLauncherBesideExecutable([]byte("wrong adjacent launcher payload"))
			}
			fixture.events = nil
			_, err = fixture.resolve(configPath, fixture.deps)
			if !errors.Is(err, ErrSandboxIntegrity) {
				t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
			}
			if !strings.Contains(err.Error(), tt.wantIn) {
				t.Errorf("error %q does not name %q", err, tt.wantIn)
			}
			if !strings.Contains(err.Error(), "does not match the pinned v1.2.0 build") {
				t.Errorf("error %q omits the pinned version", err)
			}
			if got := fixture.eventIndex("open " + cachedPath); got >= 0 {
				t.Errorf("staging consulted the cached copy after a bad higher-priority source")
			}
			assertFileContent(t, cachedPath, fixture.launcherData)
			fixture.assertAllHoldsClosed()
		})
	}
}

func TestMXCLauncherMissingHigherPrioritySourceAdvances(t *testing.T) {
	fixture := newLauncherFixture(t)
	configPath := filepath.Join(fixture.root, "configured", "wxc-exec.exe")
	if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
		t.Fatalf("mkdir configured: %v", err)
	}
	if err := os.WriteFile(configPath, fixture.launcherData, 0o700); err != nil {
		t.Fatalf("write configured launcher: %v", err)
	}
	files, err := fixture.resolve(configPath, fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)
	if files.Source != mxcSourceConfig {
		t.Errorf("Source = %q, want %q", files.Source, mxcSourceConfig)
	}
}

func TestMXCLauncherSignatureFailure(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	fixture.signatureErr = errors.New("untrusted signature")
	_, err := fixture.resolve("", fixture.deps)
	if !errors.Is(err, ErrSandboxIntegrity) {
		t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
	}
	if !strings.Contains(err.Error(), "signature") || !strings.Contains(err.Error(), fixture.launcherPath()) {
		t.Errorf("signature error %q does not name the staged launcher", err)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherStagingOrder(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)

	dirHold := fixture.eventIndex("hold " + files.Dir)
	versionHold := fixture.eventIndex("hold " + filepath.Dir(files.Launcher.Path()))
	launcherOpen := fixture.eventIndex("open " + files.Launcher.Path())
	launcherSignature := fixture.eventIndex("signature " + files.Launcher.Path())
	helperHold := fixture.eventIndex("hold " + filepath.Dir(files.Helper.Path()))
	helperOpen := fixture.eventIndex("open " + files.Helper.Path())
	runHold := fixture.eventIndex("hold " + files.RunDir)
	locksHold := fixture.eventIndex("hold " + files.LocksDir)
	for name, index := range map[string]int{
		"Dir hold": dirHold, "version hold": versionHold, "launcher open": launcherOpen,
		"launcher signature": launcherSignature, "helper hold": helperHold, "helper open": helperOpen,
		"run hold": runHold, "locks hold": locksHold,
	} {
		if index < 0 {
			t.Fatalf("missing event for %s", name)
		}
	}
	if dirHold >= versionHold || versionHold >= launcherOpen || launcherOpen >= launcherSignature {
		t.Errorf("hold and launcher verification order is wrong: %v", fixture.events)
	}
	if launcherSignature >= helperOpen {
		t.Errorf("launcher was not verified before the helper was staged: %v", fixture.events)
	}
	if helperHold >= helperOpen || helperOpen >= runHold || runHold >= locksHold {
		t.Errorf("directory holds are not established before the next stage: %v", fixture.events)
	}
}

func TestMXCLauncherHelperReuseAndRefresh(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	wantHelper := fixture.helperPath(fixture.exeData)

	first, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("first resolve: %v", err)
	}
	if first.Helper.Path() != wantHelper {
		t.Errorf("Helper = %q, want %q", first.Helper.Path(), wantHelper)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first context: %v", err)
	}

	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(wantHelper, past, past); err != nil {
		t.Fatalf("set helper mtime: %v", err)
	}
	second, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("second resolve: %v", err)
	}
	info, err := os.Stat(second.Helper.Path())
	if err != nil {
		t.Fatalf("stat reused helper: %v", err)
	}
	if !info.ModTime().Equal(past) {
		t.Errorf("helper mtime = %v, want %v (file was rewritten instead of reused)", info.ModTime(), past)
	}
	if second.Helper.Path() != wantHelper {
		t.Errorf("reused Helper = %q, want %q", second.Helper.Path(), wantHelper)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("close second context: %v", err)
	}

	newData := []byte("refreshed running steiner executable")
	if err := os.WriteFile(fixture.exe, newData, 0o700); err != nil {
		t.Fatalf("rewrite running executable: %v", err)
	}
	third, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("third resolve: %v", err)
	}
	defer closeLaunchFiles(t, third)
	wantRefreshed := fixture.helperPath(newData)
	if third.Helper.Path() != wantRefreshed {
		t.Errorf("refreshed Helper = %q, want %q", third.Helper.Path(), wantRefreshed)
	}
	assertFileContent(t, third.Helper.Path(), newData)
	if _, err := os.Stat(filepath.Dir(wantHelper)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale helper directory %s was not pruned: %v", filepath.Dir(wantHelper), err)
	}
}

func TestMXCLauncherReplacesCorruptStagedCopy(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	helperPath := fixture.helperPath(fixture.exeData)
	if err := os.MkdirAll(filepath.Dir(helperPath), 0o700); err != nil {
		t.Fatalf("mkdir helper dir: %v", err)
	}
	if err := os.WriteFile(helperPath, []byte("corrupt helper"), 0o700); err != nil {
		t.Fatalf("write corrupt helper: %v", err)
	}

	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)
	assertFileContent(t, files.Helper.Path(), fixture.exeData)
}

func TestMXCLauncherClosesHoldsOnFailure(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(*launcherFixture)
		wantErr error
	}{
		{
			name: "launcher open",
			setup: func(f *launcherFixture) {
				f.openErr[f.launcherPath()] = fmt.Errorf("%w: unexpected hard link", ErrSandboxIntegrity)
			},
			wantErr: ErrSandboxIntegrity,
		},
		{
			name: "run directory hold",
			setup: func(f *launcherFixture) {
				f.holdErr[filepath.Join(f.protectedDir(), "run")] = errors.New("directory is busy")
			},
		},
		{
			name: "staged write",
			setup: func(f *launcherFixture) {
				f.writeFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
			},
		},
		{
			name: "launcher tampered after write",
			setup: func(f *launcherFixture) {
				f.writeFile = func(path string, data []byte, mode os.FileMode) error {
					if filepath.Base(path) == mxcLauncherName {
						data = []byte("tampered launcher")
					}
					return fsatomic.WriteFile(path, data, mode)
				}
			},
			wantErr: ErrSandboxIntegrity,
		},
		{
			name: "helper tampered after write",
			setup: func(f *launcherFixture) {
				f.writeFile = func(path string, data []byte, mode os.FileMode) error {
					if filepath.Base(path) == mxcHelperName {
						data = []byte("tampered helper")
					}
					return fsatomic.WriteFile(path, data, mode)
				}
			},
			wantErr: ErrSandboxIntegrity,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newLauncherFixture(t)
			fixture.embedded = fixture.launcherData
			tt.setup(fixture)

			_, err := fixture.resolve("", fixture.deps)
			if err == nil {
				t.Fatal("resolve succeeded, want failure")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("resolve error = %v, want %v", err, tt.wantErr)
			}
			fixture.assertAllHoldsClosed()
		})
	}
}

func TestMXCLauncherPrunesStaleDirectories(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	dir := fixture.protectedDir()
	staleVersion := filepath.Join(dir, "1.2.0-aaaaaaaaaaaa")
	customVersion := filepath.Join(dir, "custom-bbbbbbbbbbbb")
	staleHelper := filepath.Join(dir, "helper", strings.Repeat("c", 12))
	staleRun := filepath.Join(dir, "run", strings.Repeat("d", 16))
	for _, path := range []string{staleVersion, customVersion, staleHelper, staleRun} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		if err := os.WriteFile(filepath.Join(path, "marker"), []byte("stale"), 0o600); err != nil {
			t.Fatalf("write marker in %s: %v", path, err)
		}
	}
	unrelated := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write unrelated file: %v", err)
	}
	fixture.renameErr[staleVersion] = errors.New("held by a live process")

	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)

	assertDirExists(t, staleVersion)
	if _, err := os.Stat(customVersion); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("custom version dir was not pruned: %v", err)
	}
	if _, err := os.Stat(staleHelper); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale helper dir was not pruned: %v", err)
	}
	if _, err := os.Stat(staleRun); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale run dir was not pruned: %v", err)
	}
	assertFileContent(t, unrelated, []byte("keep"))
	assertDirExists(t, filepath.Dir(files.Launcher.Path()))
	assertDirExists(t, filepath.Dir(files.Helper.Path()))
	assertDirExists(t, files.RunDir)
	assertDirExists(t, files.LocksDir)

	failingQuarantine := staleVersion + ".prune-"
	for _, removed := range fixture.removeCalls {
		if strings.HasPrefix(removed, failingQuarantine) {
			t.Errorf("removed a directory whose rename failed: %s", removed)
		}
	}
	if fixture.eventIndex("rename "+staleVersion) < 0 {
		t.Errorf("stale version directory was not considered for pruning")
	}
	if fixture.eventIndex("rename "+customVersion) < 0 {
		t.Errorf("custom version directory was not considered for pruning")
	}
	for _, heldPath := range []string{filepath.Dir(files.Launcher.Path()), filepath.Dir(files.Helper.Path()), files.RunDir} {
		if fixture.eventIndex("rename "+heldPath) >= 0 {
			t.Errorf("held directory %s was pruned", heldPath)
		}
	}
}

func TestMXCLauncherRunDirectoryCollision(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	first := strings.Repeat("a", 16)
	second := strings.Repeat("b", 16)
	if err := os.MkdirAll(filepath.Join(fixture.protectedDir(), "run", first), 0o700); err != nil {
		t.Fatalf("mkdir colliding run dir: %v", err)
	}
	fixture.randQueue = []string{first, second}

	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)
	if got := filepath.Base(files.RunDir); got != second {
		t.Errorf("RunDir base = %q, want %q", got, second)
	}
}

func TestMXCLauncherContextCanceled(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := resolveMXCLaunchFiles(ctx, "", fixture.deps); !errors.Is(err, context.Canceled) {
		t.Fatalf("resolve error = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(filepath.Join(fixture.cache, "steiner")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("canceled resolve created a directory: %v", err)
	}
	if fixture.embeddedCalled != 0 {
		t.Errorf("canceled resolve read the embedded launcher")
	}
}

func TestMXCLauncherCloseSharedOwnership(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	copyOfFiles := files
	if err := files.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := copyOfFiles.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
	if err := files.Close(); err != nil {
		t.Fatalf("third Close: %v", err)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherAdoptsSimultaneousCreator(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	fixture.writeFile = func(path string, data []byte, mode os.FileMode) error {
		if err := fsatomic.WriteFile(path, data, mode); err != nil {
			return err
		}
		return errors.New("lost the rename race")
	}

	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)
	assertFileContent(t, files.Launcher.Path(), fixture.launcherData)
	assertFileContent(t, files.Helper.Path(), fixture.exeData)
}

func waitLauncherSignal(t *testing.T, ch <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func TestMXCLauncherStagingLockSerializesSessions(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	sem := make(chan struct{}, 1)
	var mu sync.Mutex
	calls := 0
	bAttempting := make(chan struct{})
	fixture.deps.AcquireLock = func(ctx context.Context, path string) (filelock.Handle, error) {
		mu.Lock()
		calls++
		current := calls
		mu.Unlock()
		if current == 2 {
			close(bAttempting)
		}
		return serialLockAcquirer(sem)(ctx, path)
	}

	created := make(chan struct{})
	proceed := make(chan struct{})
	versionDir := filepath.Join(fixture.protectedDir(), versionDirName(fixture.pins))
	fixture.deps.AfterCreate = func(path string) {
		if path == versionDir {
			close(created)
			<-proceed
		}
	}

	aDone := make(chan error, 1)
	bDone := make(chan error, 1)
	go func() {
		files, err := fixture.resolve("", fixture.deps)
		if err == nil {
			err = files.Close()
		}
		aDone <- err
	}()
	waitLauncherSignal(t, created, "first session creation")
	go func() {
		files, err := fixture.resolve("", fixture.deps)
		if err == nil {
			err = files.Close()
		}
		bDone <- err
	}()
	waitLauncherSignal(t, bAttempting, "second session lock attempt")
	select {
	case err := <-bDone:
		t.Fatalf("second session finished before the first released the lock: %v", err)
	default:
	}
	close(proceed)
	if err := <-aDone; err != nil {
		t.Fatalf("first session: %v", err)
	}
	if err := <-bDone; err != nil {
		t.Fatalf("second session: %v", err)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherStagingLockFailures(t *testing.T) {
	tests := []struct {
		name    string
		acquire func(context.Context, string) (filelock.Handle, error)
		want    string
	}{
		{
			name: "unsupported",
			acquire: func(context.Context, string) (filelock.Handle, error) {
				return &testStagingLock{unsupported: true, warning: "locking unavailable"}, nil
			},
			want: "locking unavailable",
		},
		{
			name: "acquire timeout",
			acquire: func(context.Context, string) (filelock.Handle, error) {
				return nil, context.DeadlineExceeded
			},
			want: "deadline exceeded",
		},
		{
			name: "release failure",
			acquire: func(context.Context, string) (filelock.Handle, error) {
				return &testStagingLock{releaseErr: errors.New("release failed")}, nil
			},
			want: "release failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newLauncherFixture(t)
			fixture.embedded = fixture.launcherData
			fixture.deps.AcquireLock = tt.acquire

			if _, err := fixture.resolve("", fixture.deps); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("resolve error = %v, want %q", err, tt.want)
			}
			fixture.assertAllHoldsClosed()
			if tt.name != "release failure" {
				versionDir := filepath.Join(fixture.protectedDir(), versionDirName(fixture.pins))
				if _, err := os.Stat(versionDir); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("staging created %s before a usable lock: %v", versionDir, err)
				}
			}
		})
	}
}

func TestMXCLauncherRepairsStaleCachedDigest(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	first, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("prime cache: %v", err)
	}
	launcherPath := first.Launcher.Path()
	helperPath := first.Helper.Path()
	if err := first.Close(); err != nil {
		t.Fatalf("close primed context: %v", err)
	}
	if err := os.WriteFile(launcherPath, []byte("stale launcher"), 0o700); err != nil {
		t.Fatalf("corrupt launcher: %v", err)
	}
	if err := os.WriteFile(helperPath, []byte("stale helper"), 0o700); err != nil {
		t.Fatalf("corrupt helper: %v", err)
	}
	fixture.events = nil

	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)
	assertFileContent(t, launcherPath, fixture.launcherData)
	assertFileContent(t, helperPath, fixture.exeData)
	if fixture.eventIndex("write "+launcherPath) < 0 {
		t.Errorf("stale launcher was not repaired")
	}
	if fixture.eventIndex("write "+helperPath) < 0 {
		t.Errorf("stale helper was not repaired")
	}
}

func TestMXCLauncherCachedDigestRepairFailureKeepsIntegrity(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	first, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("prime cache: %v", err)
	}
	launcherPath := first.Launcher.Path()
	if err := first.Close(); err != nil {
		t.Fatalf("close primed context: %v", err)
	}
	if err := os.WriteFile(launcherPath, []byte("stale launcher"), 0o700); err != nil {
		t.Fatalf("corrupt launcher: %v", err)
	}
	fixture.writeFile = func(path string, data []byte, mode os.FileMode) error {
		if path == launcherPath {
			return errors.New("disk full")
		}
		return fsatomic.WriteFile(path, data, mode)
	}

	_, err = fixture.resolve("", fixture.deps)
	if !errors.Is(err, ErrSandboxIntegrity) {
		t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
	}
	if !strings.Contains(err.Error(), "repair staged file") || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("repair error %q lost the integrity cause or repair failure", err)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherPostWriteRetryKeepsIntegrity(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	fixture.writeFile = func(path string, data []byte, mode os.FileMode) error {
		if filepath.Base(path) == mxcHelperName {
			if err := fsatomic.WriteFile(path, []byte("corrupt helper"), mode); err != nil {
				return err
			}
			return errors.New("lost the rename race")
		}
		return fsatomic.WriteFile(path, data, mode)
	}

	_, err := fixture.resolve("", fixture.deps)
	if !errors.Is(err, ErrSandboxIntegrity) {
		t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
	}
	if !strings.Contains(err.Error(), "lost the rename race") {
		t.Errorf("error %q lost the write failure", err)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherCachedFailuresAreTerminal(t *testing.T) {
	tests := []struct {
		name  string
		setup func(*launcherFixture, string)
	}{
		{
			name: "signature",
			setup: func(f *launcherFixture, _ string) {
				f.signatureErr = errors.New("untrusted signature")
			},
		},
		{
			name: "held read",
			setup: func(f *launcherFixture, path string) {
				f.readErr[path] = errors.New("read failed")
			},
		},
		{
			name: "refused handle",
			setup: func(f *launcherFixture, path string) {
				f.openErr[path] = fmt.Errorf("%w: unexpected hard link", ErrSandboxIntegrity)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newLauncherFixture(t)
			fixture.embedded = fixture.launcherData
			first, err := fixture.resolve("", fixture.deps)
			if err != nil {
				t.Fatalf("prime cache: %v", err)
			}
			launcherPath := first.Launcher.Path()
			if err := first.Close(); err != nil {
				t.Fatalf("close primed context: %v", err)
			}
			tt.setup(fixture, launcherPath)
			fixture.events = nil

			_, err = fixture.resolve("", fixture.deps)
			if !errors.Is(err, ErrSandboxIntegrity) {
				t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
			}
			if fixture.eventIndex("write "+launcherPath) >= 0 {
				t.Errorf("terminal failure was treated as a repairable cache miss")
			}
			fixture.assertAllHoldsClosed()
		})
	}
}

func TestMXCLauncherEmptyEmbeddedPayloadIsInvalid(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = []byte{}
	fixture.writeLauncherBesideExecutable(fixture.launcherData)

	_, err := fixture.resolve("", fixture.deps)
	if !errors.Is(err, ErrSandboxIntegrity) {
		t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
	}
	if !strings.Contains(err.Error(), "embedded launcher payload is empty") {
		t.Errorf("error %q does not identify the empty embedded payload", err)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherDanglingSourcesAreErrors(t *testing.T) {
	t.Run("adjacent", func(t *testing.T) {
		fixture := newLauncherFixture(t)
		configPath := filepath.Join(fixture.root, "configured", mxcLauncherName)
		if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
			t.Fatalf("mkdir configured: %v", err)
		}
		if err := os.WriteFile(configPath, fixture.launcherData, 0o700); err != nil {
			t.Fatalf("write configured launcher: %v", err)
		}
		mustSymlink(t, filepath.Join(fixture.root, "missing-target"), filepath.Join(filepath.Dir(fixture.exe), mxcLauncherName))

		_, err := fixture.resolve(configPath, fixture.deps)
		if !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
		}
		fixture.assertAllHoldsClosed()
	})

	t.Run("configured leaf", func(t *testing.T) {
		fixture := newLauncherFixture(t)
		configPath := filepath.Join(fixture.root, "configured", mxcLauncherName)
		if err := os.MkdirAll(filepath.Dir(configPath), 0o700); err != nil {
			t.Fatalf("mkdir configured: %v", err)
		}
		mustSymlink(t, filepath.Join(fixture.root, "missing-target"), configPath)

		_, err := fixture.resolve(configPath, fixture.deps)
		if !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
		}
		fixture.assertAllHoldsClosed()
	})

	t.Run("configured dangling ancestor", func(t *testing.T) {
		fixture := newLauncherFixture(t)
		link := filepath.Join(fixture.root, "dangling-dir")
		mustSymlink(t, filepath.Join(fixture.root, "missing-dir"), link)

		_, err := fixture.resolve(filepath.Join(link, mxcLauncherName), fixture.deps)
		if !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
		}
		fixture.assertAllHoldsClosed()
	})

	t.Run("genuine absence through valid symlink", func(t *testing.T) {
		fixture := newLauncherFixture(t)
		realDir := filepath.Join(fixture.root, "real")
		if err := os.Mkdir(realDir, 0o700); err != nil {
			t.Fatalf("mkdir real: %v", err)
		}
		link := filepath.Join(fixture.root, "real-link")
		mustSymlink(t, realDir, link)

		_, err := fixture.resolve(filepath.Join(link, mxcLauncherName), fixture.deps)
		if !errors.Is(err, errMXCLauncherNotFound) {
			t.Fatalf("resolve error = %v, want errMXCLauncherNotFound", err)
		}
		fixture.assertAllHoldsClosed()
	})
}

func TestMXCLauncherPrunesPriorVersions(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	dir := fixture.protectedDir()
	prior := filepath.Join(dir, "1.1.0-aaaaaaaaaaaa")
	custom := filepath.Join(dir, "custom-bbbbbbbbbbbb")
	unrelated := filepath.Join(dir, "notes-cccccccccccc")
	for _, path := range []string{prior, custom, unrelated} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
	}

	files, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	defer closeLaunchFiles(t, files)
	for _, path := range []string{prior, custom} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("version directory %s was not pruned: %v", path, err)
		}
	}
	assertDirExists(t, unrelated)
}

func TestMXCLauncherRunDirIsNotRecreated(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	runParent := filepath.Join(fixture.protectedDir(), "run")
	var removed string
	fixture.deps.AfterCreate = func(path string) {
		if filepath.Dir(path) == runParent {
			removed = path
			_ = os.Remove(path)
		}
	}

	if _, err := fixture.resolve("", fixture.deps); err == nil {
		t.Fatal("resolve succeeded after the run directory disappeared before its hold")
	}
	if removed == "" {
		t.Fatal("run directory creation seam was not reached")
	}
	if _, err := os.Stat(removed); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("run directory %s was recreated instead of failing the hold: %v", removed, err)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherStagingLockFileIsStable(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	lockPath := filepath.Join(fixture.protectedDir(), mxcStagingLockName)

	first, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("first resolve: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("close first context: %v", err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("staging lock file %s: %v", lockPath, err)
	}

	second, err := fixture.resolve("", fixture.deps)
	if err != nil {
		t.Fatalf("second resolve: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("close second context: %v", err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("staging lock file %s was pruned: %v", lockPath, err)
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherInitialDualSentinelErrorPreventsWrite(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	launcherPath := fixture.launcherPath()
	baseOpen := fixture.deps.OpenHeld
	dual := errors.Join(ErrSandboxIntegrity, fs.ErrNotExist)
	fixture.deps.OpenHeld = func(path string) (heldReadableFile, error) {
		if path == launcherPath {
			return nil, dual
		}
		return baseOpen(path)
	}
	fixture.events = nil

	_, err := fixture.resolve("", fixture.deps)
	if !errors.Is(err, ErrSandboxIntegrity) {
		t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
	}
	if fixture.eventIndex("write "+launcherPath) >= 0 {
		t.Error("dual-sentinel open error was treated as a missing cache entry and written")
	}
	fixture.assertAllHoldsClosed()
}

func TestMXCLauncherRetryDualSentinelPreservesCauses(t *testing.T) {
	fixture := newLauncherFixture(t)
	fixture.embedded = fixture.launcherData
	launcherPath := fixture.launcherPath()
	writeErr := errors.New("write failed")
	retryErr := errors.Join(ErrSandboxIntegrity, fs.ErrNotExist, errors.New("retry failed"))
	baseOpen := fixture.deps.OpenHeld
	calls := 0
	fixture.deps.OpenHeld = func(path string) (heldReadableFile, error) {
		if path != launcherPath {
			return baseOpen(path)
		}
		calls++
		if calls == 1 {
			return nil, fs.ErrNotExist
		}
		return nil, retryErr
	}
	fixture.writeFile = func(path string, data []byte, mode os.FileMode) error {
		if path == launcherPath {
			return writeErr
		}
		return fsatomic.WriteFile(path, data, mode)
	}

	_, err := fixture.resolve("", fixture.deps)
	if !errors.Is(err, ErrSandboxIntegrity) {
		t.Fatalf("resolve error = %v, want ErrSandboxIntegrity", err)
	}
	if !errors.Is(err, writeErr) {
		t.Errorf("resolve error = %v, want the write failure preserved", err)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("resolve error = %v, want the retry's fs.ErrNotExist preserved", err)
	}
	if calls != 2 {
		t.Errorf("OpenHeld calls for %s = %d, want 2", launcherPath, calls)
	}
	fixture.assertAllHoldsClosed()
}
