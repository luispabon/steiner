//go:build windows

package sandbox

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// mxcSealTestRunDir creates an empty run directory under the canonical temp
// root, so every path the seal sees is spelled the way the DOS final-path API
// reports it.
func mxcSealTestRunDir(t *testing.T) string {
	t.Helper()
	runDir := filepath.Join(canonicalMXCWindowsRoot(t), "run")
	if err := os.Mkdir(runDir, 0o700); err != nil {
		t.Fatalf("create run directory: %v", err)
	}
	return runDir
}

// mxcSealTestNames replaces the sealed-name source with a fixed sequence for
// the duration of the test.
func mxcSealTestNames(t *testing.T, names ...string) {
	t.Helper()
	previous := mxcSealRandName
	mxcSealRandName = func() (string, error) {
		if len(names) == 0 {
			return "", errors.New("test name source exhausted")
		}
		name := names[0]
		names = names[1:]
		return name, nil
	}
	t.Cleanup(func() { mxcSealRandName = previous })
}

// mxcSealTestIdentity returns the identity of the file at path through the same
// protected hold the seal reads it from.
func mxcSealTestIdentity(t *testing.T, path string) mxcSealIdentity {
	t.Helper()
	held, err := openMXCHeldFile(path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	defer func() { _ = held.Close() }()
	file, ok := held.(*mxcWindowsHeldFile)
	if !ok {
		t.Fatalf("open %s: hold is %T, want *mxcWindowsHeldFile", path, held)
	}
	identity, err := mxcSealIdentityOf(file.handle)
	if err != nil {
		t.Fatalf("inspect %s: %v", path, err)
	}
	return identity
}

// mxcSealTestHexName reports whether name is exactly 16 hex characters.
func mxcSealTestHexName(name string) bool {
	if len(name) != mxcSealNameLength {
		return false
	}
	_, err := hex.DecodeString(name)
	return err == nil
}

func TestMXCSealPolicyLifecycle(t *testing.T) {
	runDir := mxcSealTestRunDir(t)
	policy := []byte("{\n  \"version\": \"1.0.0\"\n}\n")
	path, digest, release, err := sealMXCPolicy(runDir, policy)
	if err != nil {
		t.Fatalf("seal mxc policy: %v", err)
	}
	if release == nil {
		t.Fatal("seal mxc policy returned no release")
	}
	released := false
	t.Cleanup(func() {
		if !released {
			_ = release()
		}
	})

	if filepath.Dir(path) != runDir {
		t.Errorf("sealed policy %q is not directly under %q", path, runDir)
	}
	name := filepath.Base(path)
	if !strings.HasSuffix(name, mxcSealSuffix) || !mxcSealTestHexName(strings.TrimSuffix(name, mxcSealSuffix)) {
		t.Errorf("sealed policy name %q is not 16 hex characters plus %s", name, mxcSealSuffix)
	}
	if want := sha256Hex(policy); digest != want {
		t.Errorf("digest = %q, want %q", digest, want)
	}

	// The retained hold shares read only: a second reader sees the sealed bytes,
	// while a write, a rename and a delete are all refused.
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read sealed policy through a second reader: %v", err)
	}
	if !bytes.Equal(got, policy) {
		t.Errorf("sealed policy content %q, want %q", got, policy)
	}
	assertWriteOpenFails(t, path)
	assertRenameFails(t, path)
	if err := os.Remove(path); err == nil {
		t.Errorf("removed the sealed policy while the hold was open: %s", path)
	}

	if err := release(); err != nil {
		t.Fatalf("release sealed policy: %v", err)
	}
	released = true
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat released policy %q: %v, want not exist", path, err)
	}
	if err := release(); err != nil {
		t.Errorf("second release: %v", err)
	}
	entries, err := os.ReadDir(runDir)
	if err != nil {
		t.Fatalf("read run directory: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("run directory holds %d entries after release, want 0", len(entries))
	}
}

func TestMXCSealPolicyWriterIsExclusive(t *testing.T) {
	runDir := mxcSealTestRunDir(t)
	ran := false
	mxcSealTestDuringWrite = func(path string) {
		ran = true
		if reader, err := os.Open(path); err == nil {
			_ = reader.Close()
			t.Errorf("opened %s for reading while the exclusive writer held it", path)
		}
		assertWriteOpenFails(t, path)
		assertRenameFails(t, path)
	}
	t.Cleanup(func() { mxcSealTestDuringWrite = nil })

	_, _, release, err := sealMXCPolicy(runDir, []byte("policy bytes"))
	if err != nil {
		t.Fatalf("seal mxc policy: %v", err)
	}
	if !ran {
		t.Fatal("the writer hook never ran")
	}
	if err := release(); err != nil {
		t.Errorf("release sealed policy: %v", err)
	}
}

func TestMXCSealPolicyNameCollision(t *testing.T) {
	runDir := mxcSealTestRunDir(t)
	taken := strings.Repeat("ab", mxcSealNameLength/2)
	fresh := strings.Repeat("cd", mxcSealNameLength/2)
	existing := []byte("left behind by another attempt")
	takenPath := filepath.Join(runDir, taken+mxcSealSuffix)
	if err := os.WriteFile(takenPath, existing, 0o600); err != nil {
		t.Fatalf("write the taken entry: %v", err)
	}
	mxcSealTestNames(t, taken, fresh)

	path, _, release, err := sealMXCPolicy(runDir, []byte("policy bytes"))
	if err != nil {
		t.Fatalf("seal mxc policy: %v", err)
	}
	if want := filepath.Join(runDir, fresh+mxcSealSuffix); path != want {
		t.Errorf("sealed policy path %q, want the next name %q", path, want)
	}
	if got, err := os.ReadFile(takenPath); err != nil || !bytes.Equal(got, existing) {
		t.Errorf("taken entry content %q (%v), want it untouched", got, err)
	}
	if err := release(); err != nil {
		t.Errorf("release sealed policy: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat released policy %q: %v, want not exist", path, err)
	}
	if got, err := os.ReadFile(takenPath); err != nil || !bytes.Equal(got, existing) {
		t.Errorf("taken entry content after release %q (%v), want it untouched", got, err)
	}
}

func TestMXCSealPolicyCreationFailureDoesNotRetry(t *testing.T) {
	missing := filepath.Join(canonicalMXCWindowsRoot(t), "absent")
	calls := 0
	previous := mxcSealRandName
	mxcSealRandName = func() (string, error) {
		calls++
		return strings.Repeat("ef", mxcSealNameLength/2), nil
	}
	t.Cleanup(func() { mxcSealRandName = previous })

	path, digest, release, err := sealMXCPolicy(missing, []byte("policy bytes"))
	if err == nil {
		if release != nil {
			_ = release()
		}
		t.Fatal("sealed a policy into a missing run directory")
	}
	if calls != 1 {
		t.Errorf("name source called %d times, want 1: only a name collision retries", calls)
	}
	if path != "" || digest != "" || release != nil {
		t.Errorf("failed seal returned path %q, digest %q, release present %v", path, digest, release != nil)
	}
}

func TestMXCSealPolicyRejectsMalformedName(t *testing.T) {
	runDir := mxcSealTestRunDir(t)
	mxcSealTestNames(t, "not-hex-at-all!!", strings.Repeat("0a", mxcSealNameLength/2))
	if _, _, release, err := sealMXCPolicy(runDir, []byte("policy bytes")); err == nil {
		if release != nil {
			_ = release()
		}
		t.Fatal("sealed a policy under a malformed name")
	}
	entries, err := os.ReadDir(runDir)
	if err != nil {
		t.Fatalf("read run directory: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("run directory holds %d entries after a refused name, want 0", len(entries))
	}
}

func TestMXCSealPolicyRefusesReplacement(t *testing.T) {
	runDir := mxcSealTestRunDir(t)
	replacement := []byte("replacement standing in for the sealed policy")
	sealed := ""
	mxcSealTestAfterWriterClose = func(path string) {
		sealed = path
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove the freshly written entry: %v", err)
		}
		if err := os.WriteFile(path, replacement, 0o600); err != nil {
			t.Fatalf("write the replacement: %v", err)
		}
	}
	t.Cleanup(func() { mxcSealTestAfterWriterClose = nil })

	path, digest, release, err := sealMXCPolicy(runDir, []byte("policy bytes"))
	if err == nil {
		if release != nil {
			_ = release()
		}
		t.Fatal("sealed a policy over a replacement file")
	}
	if !errors.Is(err, ErrSandboxIntegrity) {
		t.Errorf("seal error %v does not report an integrity failure", err)
	}
	if path != "" || digest != "" || release != nil {
		t.Errorf("failed seal returned path %q, digest %q, release present %v", path, digest, release != nil)
	}
	got, readErr := os.ReadFile(sealed)
	if readErr != nil {
		t.Fatalf("read the replacement at %s: %v", sealed, readErr)
	}
	if !bytes.Equal(got, replacement) {
		t.Errorf("replacement content %q, want it untouched", got)
	}
}

func TestMXCSealVerifyRejectsDigestAndIdentityMismatch(t *testing.T) {
	root := canonicalMXCWindowsRoot(t)
	path := filepath.Join(root, "sealed"+mxcSealSuffix)
	content := []byte("sealed policy bytes")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write the sealed file: %v", err)
	}
	held, err := openMXCHeldFile(path)
	if err != nil {
		t.Fatalf("open the sealed file: %v", err)
	}
	t.Cleanup(func() { _ = held.Close() })
	file, ok := held.(*mxcWindowsHeldFile)
	if !ok {
		t.Fatalf("hold is %T, want *mxcWindowsHeldFile", held)
	}
	identity, err := mxcSealIdentityOf(file.handle)
	if err != nil {
		t.Fatalf("inspect the sealed file: %v", err)
	}

	if err := mxcSealVerifyHeld(held, path, identity, sha256Hex(content)); err != nil {
		t.Errorf("verify matching identity and digest: %v", err)
	}
	if err := mxcSealVerifyHeld(held, path, identity, sha256Hex([]byte("other bytes"))); !errors.Is(err, ErrSandboxIntegrity) {
		t.Errorf("digest mismatch error %v does not report an integrity failure", err)
	}
	other := identity
	other.fileIndexLo++
	if err := mxcSealVerifyHeld(held, path, other, sha256Hex(content)); !errors.Is(err, ErrSandboxIntegrity) {
		t.Errorf("identity mismatch error %v does not report an integrity failure", err)
	}
}

func TestMXCSealRemoveOwnedRefusesReplacement(t *testing.T) {
	runDir := mxcSealTestRunDir(t)
	path := filepath.Join(runDir, strings.Repeat("0f", mxcSealNameLength/2)+mxcSealSuffix)
	if err := os.WriteFile(path, []byte("sealed policy bytes"), 0o600); err != nil {
		t.Fatalf("write the sealed file: %v", err)
	}
	sealed := mxcSealTestIdentity(t, path)

	replacement := []byte("replacement after the hold closed")
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove the sealed file: %v", err)
	}
	if err := os.WriteFile(path, replacement, 0o600); err != nil {
		t.Fatalf("write the replacement: %v", err)
	}
	if err := mxcSealRemoveOwned(path, sealed); !errors.Is(err, ErrSandboxIntegrity) {
		t.Errorf("removing a replaced name reported %v, want an integrity failure", err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, replacement) {
		t.Errorf("replacement content %q (%v), want it left in place", got, err)
	}

	own := mxcSealTestIdentity(t, path)
	if err := mxcSealRemoveOwned(path, own); err != nil {
		t.Fatalf("remove the owned entry: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat removed entry %q: %v, want not exist", path, err)
	}
	if err := mxcSealRemoveOwned(path, own); err != nil {
		t.Errorf("remove an already removed entry: %v", err)
	}
}
