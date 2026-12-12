//go:build windows

package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// mxcAuthenticodeFixtureEnv names an out-of-band pinned launcher used for a
// real Authenticode check. Ordinary tests never depend on it: without the
// fixture present the check skips.
const mxcAuthenticodeFixtureEnv = "STEINER_MXC_AUTHENTICODE_FIXTURE"

// mxcAuthenticodeFixturePath is the default read-only pinned launcher on the
// standard-user test VM.
const mxcAuthenticodeFixturePath = `C:\winsbx-x7\mxc\wxc-exec.exe`

// canonicalMXCWindowsRoot returns the temp root spelled the way the DOS
// final-path API reports it. Holds compare the handle's final path against the
// long spelling of the requested path, so an inherited 8.3 spelling would pass,
// but a subst or junction-spelled root would still fail every hold for a reason
// unrelated to the test.
func canonicalMXCWindowsRoot(t *testing.T) string {
	t.Helper()
	root, err := resolveMXCWindowsPath(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temp root: %v", err)
	}
	return root
}

// windowsLauncherFixture stages a synthetic launcher with the real Windows
// holds. Holding tests replace only the signature check, which has its own
// tests against real files.
type windowsLauncherFixture struct {
	cache string
	pins  mxcLaunchPins
	deps  launcherDeps
}

func newWindowsLauncherFixture(t *testing.T) *windowsLauncherFixture {
	t.Helper()
	root := canonicalMXCWindowsRoot(t)
	cache := filepath.Join(root, "cache")
	if err := os.Mkdir(cache, 0o700); err != nil {
		t.Fatalf("mkdir cache: %v", err)
	}
	exe := filepath.Join(root, "bin", mxcHelperName)
	if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
		t.Fatalf("mkdir bin: %v", err)
	}
	if err := os.WriteFile(exe, []byte("synthetic running steiner build"), 0o700); err != nil {
		t.Fatalf("write synthetic executable: %v", err)
	}
	data := []byte("synthetic pinned wxc-exec launcher payload")
	fixture := &windowsLauncherFixture{cache: cache, pins: pinsFor(data)}
	fixture.deps = mxcLauncherDeps()
	fixture.deps.CacheDir = func() (string, error) { return cache, nil }
	fixture.deps.ExecutablePath = func() (string, error) { return exe, nil }
	fixture.deps.Embedded = func() []byte { return data }
	fixture.deps.Pins = fixture.pins
	fixture.deps.VerifySignature = func(heldReadableFile) error { return nil }
	return fixture
}

func (f *windowsLauncherFixture) protectedDir() string { return mxcProtectedDir(f.cache) }

func (f *windowsLauncherFixture) resolve(t *testing.T) mxcLaunchFiles {
	t.Helper()
	files, err := resolveMXCLaunchFiles(context.Background(), "", f.deps)
	if err != nil {
		t.Fatalf("resolve MXC launch files: %v", err)
	}
	return files
}

// assertRenameFails proves path cannot be renamed while a hold is open: the
// held handle withholds FILE_SHARE_DELETE.
func assertRenameFails(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat %s before rename attempt: %v", path, err)
	}
	moved := path + ".held"
	if err := os.Rename(path, moved); err == nil {
		_ = os.Rename(moved, path)
		t.Errorf("renamed %s while it was held open", path)
	}
}

// assertWriteOpenFails proves the file hold shares read only.
func assertWriteOpenFails(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat %s before write attempt: %v", path, err)
	}
	file, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err == nil {
		_ = file.Close()
		t.Errorf("opened %s for writing while it was held open", path)
	}
}

func TestMXCLauncherWindowsDirectoryHolds(t *testing.T) {
	fixture := newWindowsLauncherFixture(t)
	files := fixture.resolve(t)
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = files.Close()
		}
	})

	if files.Dir != fixture.protectedDir() {
		t.Errorf("held protected directory %q, want %q", files.Dir, fixture.protectedDir())
	}
	versionDir := filepath.Join(files.Dir, versionDirName(fixture.pins))
	wantLauncher := filepath.Join(versionDir, mxcLauncherName)
	if got := files.Launcher.Path(); got != wantLauncher {
		t.Errorf("held launcher path %q, want %q", got, wantLauncher)
	}
	if !filepath.IsAbs(files.Launcher.Path()) || !filepath.IsAbs(files.Helper.Path()) {
		t.Errorf("holds carry non-absolute paths: launcher %q, helper %q", files.Launcher.Path(), files.Helper.Path())
	}

	// Work inside a held directory is unaffected: only the directory object
	// itself is protected from rename and removal.
	probe := filepath.Join(files.Dir, "probe.txt")
	if err := os.WriteFile(probe, []byte("probe"), 0o600); err != nil {
		t.Fatalf("write inside held directory: %v", err)
	}
	renamed := probe + ".renamed"
	if err := os.Rename(probe, renamed); err != nil {
		t.Errorf("rename inside held directory: %v", err)
	}
	if err := os.Remove(renamed); err != nil {
		t.Errorf("remove inside held directory: %v", err)
	}

	assertRenameFails(t, versionDir)
	assertRenameFails(t, files.RunDir)
	assertRenameFails(t, files.Dir)
	if err := os.Remove(files.LocksDir); err == nil {
		t.Errorf("removed held locks directory %s", files.LocksDir)
	}

	assertWriteOpenFails(t, files.Launcher.Path())
	assertWriteOpenFails(t, files.Helper.Path())
	assertRenameFails(t, files.Launcher.Path())

	if err := files.Close(); err != nil {
		t.Fatalf("close launch holds: %v", err)
	}
	closed = true

	if err := os.Remove(files.LocksDir); err != nil {
		t.Errorf("remove locks directory after close: %v", err)
	}
	if err := os.Rename(versionDir, versionDir+".released"); err != nil {
		t.Errorf("rename version directory after close: %v", err)
	}
	if err := os.Rename(files.RunDir, files.RunDir+".released"); err != nil {
		t.Errorf("rename run directory after close: %v", err)
	}
	if err := os.Rename(files.Dir, files.Dir+".released"); err != nil {
		t.Errorf("rename protected directory after close: %v", err)
	}
}

func TestMXCLauncherWindowsFileHolds(t *testing.T) {
	root := canonicalMXCWindowsRoot(t)
	path := filepath.Join(root, mxcLauncherName)
	data := []byte("synthetic protected launcher bytes for sharing checks")
	if err := os.WriteFile(path, data, 0o700); err != nil {
		t.Fatalf("write protected file: %v", err)
	}

	held, err := openMXCHeldFile(path)
	if err != nil {
		t.Fatalf("open held file: %v", err)
	}
	closed := false
	t.Cleanup(func() {
		if !closed {
			_ = held.Close()
		}
	})
	if got := held.Path(); got != path {
		t.Errorf("held path %q, want %q", got, path)
	}
	if got := held.Size(); got != int64(len(data)) {
		t.Errorf("held size %d, want %d", got, len(data))
	}
	got := make([]byte, len(data))
	if _, err := held.ReadAt(got, 0); err != nil {
		t.Fatalf("read held file: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("held file read %q, want %q", got, data)
	}

	// Sharing read still lets readers in; a write, rename or delete does not.
	reader, err := os.Open(path)
	if err != nil {
		t.Fatalf("open second reader: %v", err)
	}
	second, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read through second reader: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("close second reader: %v", err)
	}
	if !bytes.Equal(second, data) {
		t.Errorf("second reader saw %q, want %q", second, data)
	}
	assertWriteOpenFails(t, path)
	assertRenameFails(t, path)
	if err := os.Remove(path); err == nil {
		t.Errorf("removed held file %s", path)
	}

	if err := held.Close(); err != nil {
		t.Fatalf("close held file: %v", err)
	}
	closed = true
	if err := held.Close(); err != nil {
		t.Errorf("second close of held file: %v", err)
	}
	if err := os.Rename(path, path+".released"); err != nil {
		t.Errorf("rename held file after close: %v", err)
	}
}

func TestMXCLauncherWindowsHoldsRejectAliasesAndShapes(t *testing.T) {
	root := canonicalMXCWindowsRoot(t)
	dir := filepath.Join(root, "protected-directory")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir protected-directory: %v", err)
	}
	file := filepath.Join(dir, mxcLauncherName)
	if err := os.WriteFile(file, []byte("unsigned ordinary file"), 0o700); err != nil {
		t.Fatalf("write protected file: %v", err)
	}

	t.Run("directory is not a held file", func(t *testing.T) {
		if _, err := openMXCHeldFile(dir); !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("open directory as held file: %v, want integrity error", err)
		}
	})
	t.Run("file is not a held directory", func(t *testing.T) {
		if _, err := holdMXCWindowsDir(file); !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("hold file as directory: %v, want integrity error", err)
		}
	})
	t.Run("relative path", func(t *testing.T) {
		if _, err := openMXCHeldFile(mxcLauncherName); err == nil {
			t.Fatal("opened a relative path as a held file")
		}
	})
	t.Run("missing file stays missing", func(t *testing.T) {
		missing := filepath.Join(dir, "absent.exe")
		_, err := openMXCHeldFile(missing)
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("open missing file: %v, want fs.ErrNotExist", err)
		}
		if errors.Is(err, ErrSandboxIntegrity) {
			t.Errorf("missing file reported as integrity failure: %v", err)
		}
		if _, err := holdMXCWindowsDir(filepath.Join(root, "absent")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("hold missing directory: %v, want fs.ErrNotExist", err)
		}
	})
	t.Run("symlink to file", func(t *testing.T) {
		link := filepath.Join(root, "link.exe")
		if err := os.Symlink(file, link); err != nil {
			t.Skipf("cannot create symlink on this host: %v", err)
		}
		if _, err := openMXCHeldFile(link); !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("open symlinked file: %v, want integrity error", err)
		}
	})
	t.Run("symlink to directory", func(t *testing.T) {
		link := filepath.Join(root, "link-dir")
		if err := os.Symlink(dir, link); err != nil {
			t.Skipf("cannot create symlink on this host: %v", err)
		}
		if _, err := holdMXCWindowsDir(link); !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("hold symlinked directory: %v, want integrity error", err)
		}
	})
	t.Run("junction to directory", func(t *testing.T) {
		link := filepath.Join(root, "junction-dir")
		out, err := exec.CommandContext(t.Context(), "cmd", "/c", "mklink", "/J", link, dir).CombinedOutput()
		if err != nil {
			t.Skipf("mklink /J unavailable: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		if _, err := holdMXCWindowsDir(link); !errors.Is(err, ErrSandboxIntegrity) {
			t.Fatalf("hold junction %q: %v, want integrity error", link, err)
		}
	})
}

// TestMXCLauncherWindowsHoldsAcceptShortAliases proves an 8.3 spelling of the
// very same object is the same hold: it opens, it names the requested spelling,
// and it still withholds rename and write access on the real object.
func TestMXCLauncherWindowsHoldsAcceptShortAliases(t *testing.T) {
	root := canonicalMXCWindowsRoot(t)
	dir := filepath.Join(root, "protected-directory-with-a-long-name")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatalf("mkdir protected-directory-with-a-long-name: %v", err)
	}

	t.Run("directory", func(t *testing.T) {
		short := windowsShortPath(t, dir)
		held, err := holdMXCWindowsDir(short)
		if err != nil {
			t.Fatalf("hold 8.3 spelling %q: %v", short, err)
		}
		if got := held.Path(); got != short {
			t.Errorf("held path %q, want the requested spelling %q", got, short)
		}
		assertRenameFails(t, dir)
		if err := held.Close(); err != nil {
			t.Fatalf("close the held directory: %v", err)
		}
	})

	t.Run("file", func(t *testing.T) {
		data := []byte("unsigned ordinary file")
		path := filepath.Join(dir, "launcher-with-a-long-name.exe")
		if err := os.WriteFile(path, data, 0o700); err != nil {
			t.Fatalf("write protected file: %v", err)
		}
		short := windowsShortPath(t, path)
		held, err := openMXCHeldFile(short)
		if err != nil {
			t.Fatalf("open 8.3 spelling %q: %v", short, err)
		}
		if got := held.Size(); got != int64(len(data)) {
			t.Errorf("held size %d, want %d", got, len(data))
		}
		assertWriteOpenFails(t, path)
		if err := held.Close(); err != nil {
			t.Fatalf("close the held file: %v", err)
		}
	})
}

func TestMXCLauncherWindowsHardLinkRefused(t *testing.T) {
	root := canonicalMXCWindowsRoot(t)
	path := filepath.Join(root, mxcLauncherName)
	if err := os.WriteFile(path, []byte("unsigned ordinary file"), 0o700); err != nil {
		t.Fatalf("write protected file: %v", err)
	}
	if err := os.Link(path, filepath.Join(root, "second-link.exe")); err != nil {
		t.Fatalf("create hard link: %v", err)
	}
	if _, err := openMXCHeldFile(path); !errors.Is(err, ErrSandboxIntegrity) {
		t.Fatalf("open hard-linked file: %v, want integrity error", err)
	}
}

func TestMXCLauncherWindowsUnsignedRejected(t *testing.T) {
	root := canonicalMXCWindowsRoot(t)
	path := filepath.Join(root, mxcLauncherName)
	if err := os.WriteFile(path, []byte("unsigned ordinary file"), 0o700); err != nil {
		t.Fatalf("write unsigned file: %v", err)
	}
	held, err := openMXCHeldFile(path)
	if err != nil {
		t.Fatalf("open held file: %v", err)
	}
	defer func() { _ = held.Close() }()
	if err := mxcLauncherDeps().VerifySignature(held); !errors.Is(err, ErrSandboxIntegrity) {
		t.Fatalf("unsigned file verification: %v, want integrity error", err)
	}
}

// windowsForeignHeld is a hold type the Windows adapters did not create.
type windowsForeignHeld struct{}

func (windowsForeignHeld) Path() string                      { return "foreign" }
func (windowsForeignHeld) ReadAt([]byte, int64) (int, error) { return 0, io.EOF }
func (windowsForeignHeld) Size() int64                       { return 0 }
func (windowsForeignHeld) Close() error                      { return nil }

func TestMXCLauncherWindowsSignatureRequiresHeldHandle(t *testing.T) {
	verify := mxcLauncherDeps().VerifySignature
	if verify == nil {
		t.Fatal("Windows launcher dependencies have no signature verifier")
	}
	if err := verify(nil); !errors.Is(err, ErrSandboxIntegrity) {
		t.Errorf("verify nil hold: %v, want integrity error", err)
	}
	if err := verify(windowsForeignHeld{}); !errors.Is(err, ErrSandboxIntegrity) {
		t.Errorf("verify foreign hold: %v, want integrity error", err)
	}

	root := canonicalMXCWindowsRoot(t)
	path := filepath.Join(root, mxcLauncherName)
	if err := os.WriteFile(path, []byte("unsigned ordinary file"), 0o700); err != nil {
		t.Fatalf("write unsigned file: %v", err)
	}
	held, err := openMXCHeldFile(path)
	if err != nil {
		t.Fatalf("open held file: %v", err)
	}
	if err := held.Close(); err != nil {
		t.Fatalf("close held file: %v", err)
	}
	if err := verify(held); err == nil || !strings.Contains(err.Error(), "held Windows file handle") {
		t.Errorf("verify closed hold: %v, want a refused-handle integrity error", err)
	}
}

func TestMXCLauncherWindowsDepsUsePlatformDefaults(t *testing.T) {
	deps := mxcLauncherDeps()
	if deps.HoldDir == nil || deps.OpenHeld == nil || deps.VerifySignature == nil {
		t.Fatal("Windows deps must supply holds and signature verification")
	}
	if deps.CacheDir != nil || deps.ExecutablePath != nil || deps.Embedded != nil {
		t.Errorf("Windows deps must keep the platform cache, executable and embed defaults")
	}
}

// TestMXCLauncherWindowsPinnedAuthenticodeFixture proves the packaged launcher
// verifies: it checks the pinned size and digest through the held handle first,
// so a passing signature refers to the exact pinned payload instead of any
// signed file. The fixture is supplied out of band, so ordinary tests never
// depend on a signed binary:
//
//	STEINER_MXC_AUTHENTICODE_FIXTURE=C:\winsbx-x7\mxc\wxc-exec.exe go test ./internal/sandbox -run PinnedAuthenticodeFixture
func TestMXCLauncherWindowsPinnedAuthenticodeFixture(t *testing.T) {
	path := os.Getenv(mxcAuthenticodeFixtureEnv)
	if path == "" {
		path = mxcAuthenticodeFixturePath
	}
	if _, err := os.Stat(path); err != nil {
		t.Skipf("no pinned Authenticode fixture at %s (set %s): %v", path, mxcAuthenticodeFixtureEnv, err)
	}
	held, err := openMXCHeldFile(path)
	if err != nil {
		t.Fatalf("open pinned launcher fixture %s: %v", path, err)
	}
	defer func() { _ = held.Close() }()
	if got := held.Size(); got != mxcLauncherSize {
		t.Fatalf("pinned launcher fixture %s: size %d, pinned launcher size %d", path, got, mxcLauncherSize)
	}
	sum, err := hashHeldFile(held, held.Size())
	if err != nil {
		t.Fatalf("hash pinned launcher fixture %s: %v", path, err)
	}
	if !strings.EqualFold(sum, mxcLauncherSHA256) {
		t.Fatalf("pinned launcher fixture %s: sha256 %s, pinned launcher sha256 %s", path, sum, mxcLauncherSHA256)
	}
	if err := mxcLauncherDeps().VerifySignature(held); err != nil {
		t.Fatalf("pinned launcher fixture %s did not verify: %v", path, err)
	}
}
