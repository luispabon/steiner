package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

const testTmpLockWindowsParent = `C:\Projects\demo\.steiner\tmp\sandbox-tmp`

// testTmpLockKey computes the lock key independently of tmpLockKey: sha256 of
// the final parent path folded to lower case.
func testTmpLockKey(parent string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(parent)))
	return hex.EncodeToString(sum[:8])
}

// resolveTo returns a resolver that reports final as the parent's final path.
func resolveTo(final string, calls *int) func(string) (string, error) {
	return func(string) (string, error) {
		if calls != nil {
			*calls++
		}
		return final, nil
	}
}

func TestTmpLockPaths_MapsParentAndPerDirLocks(t *testing.T) {
	const locksDir = `C:\Users\steiner\AppData\Local\steiner\mxc\locks`
	parentLock, dirLock, err := tmpLockPaths(locksDir, testTmpLockWindowsParent, resolveTo(testTmpLockWindowsParent, nil))
	if err != nil {
		t.Fatalf("tmpLockPaths: %v", err)
	}
	key := testTmpLockKey(testTmpLockWindowsParent)
	if len(key) != 16 {
		t.Fatalf("test key length = %d, want 16", len(key))
	}
	wantParent := locksDir + `\` + key + `.cleanup.lock`
	if parentLock != wantParent {
		t.Errorf("parentLock = %q, want %q", parentLock, wantParent)
	}
	wantDir := locksDir + `\` + key + `-0123456789abcdef.lock`
	if got := dirLock("0123456789abcdef"); got != wantDir {
		t.Errorf("dirLock = %q, want %q", got, wantDir)
	}
	if strings.Contains(parentLock, "/") {
		t.Errorf("parentLock = %q, want Windows separators only", parentLock)
	}
}

func TestTmpLockPaths_KeyFoldsCaseAndSeparators(t *testing.T) {
	locksDir := `C:\locks`
	aliases := []string{
		testTmpLockWindowsParent,
		`c:\projects\demo\.steiner\tmp\sandbox-tmp`,
		`C:/Projects/Demo/.steiner/tmp/sandbox-tmp`,
		testTmpLockWindowsParent + `\`,
	}
	var want string
	for _, alias := range aliases {
		parentLock, _, err := tmpLockPaths(locksDir, alias, resolveTo(alias, nil))
		if err != nil {
			t.Fatalf("tmpLockPaths(%q): %v", alias, err)
		}
		if want == "" {
			want = parentLock
			continue
		}
		if parentLock != want {
			t.Errorf("parent lock for alias %q = %q, want %q", alias, parentLock, want)
		}
	}

	other, _, err := tmpLockPaths(locksDir, `C:\Projects\second\.steiner\tmp\sandbox-tmp`, resolveTo(`C:\Projects\second\.steiner\tmp\sandbox-tmp`, nil))
	if err != nil {
		t.Fatalf("tmpLockPaths for another parent: %v", err)
	}
	if other == want {
		t.Errorf("different parents share the lock key: %q", other)
	}
}

func TestTmpLockPaths_HashesTheResolvedParent(t *testing.T) {
	locksDir := `C:\locks`
	const junction = `C:\link\.steiner\tmp\sandbox-tmp`
	const final = `C:\real\.steiner\tmp\sandbox-tmp`
	calls := 0
	parentLock, _, err := tmpLockPaths(locksDir, junction, resolveTo(final, &calls))
	if err != nil {
		t.Fatalf("tmpLockPaths: %v", err)
	}
	if calls != 1 {
		t.Errorf("resolver calls = %d, want 1", calls)
	}
	if want := locksDir + `\` + testTmpLockKey(final) + `.cleanup.lock`; parentLock != want {
		t.Errorf("parentLock = %q, want the resolved parent's key %q", parentLock, want)
	}
}

func TestTmpLockPaths_WindowsJoinsRegardlessOfHost(t *testing.T) {
	tests := []struct {
		name     string
		locksDir string
	}{
		{name: "posix separators", locksDir: `/tmp/locks`},
		{name: "trailing separator", locksDir: `C:\locks\`},
		{name: "drive root", locksDir: `C:\`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parentLock, dirLock, err := tmpLockPaths(tt.locksDir, testTmpLockWindowsParent, resolveTo(testTmpLockWindowsParent, nil))
			if err != nil {
				t.Fatalf("tmpLockPaths: %v", err)
			}
			trimmed := strings.TrimRight(tt.locksDir, `\/`)
			wantPrefix := trimmed + `\` + testTmpLockKey(testTmpLockWindowsParent)
			if !strings.HasPrefix(parentLock, wantPrefix+".cleanup.lock") {
				t.Errorf("parentLock = %q, want prefix %q", parentLock, wantPrefix)
			}
			if !strings.HasPrefix(dirLock("abc"), wantPrefix+"-abc.lock") {
				t.Errorf("dirLock = %q, want prefix %q", dirLock("abc"), wantPrefix)
			}
			if strings.Contains(parentLock, `\\`) || strings.Contains(parentLock, `//`) {
				t.Errorf("parentLock = %q, want no doubled separators", parentLock)
			}
		})
	}
}

func TestTmpLockPaths_PropagatesResolverError(t *testing.T) {
	sentinel := errors.New("junction target missing")
	_, _, err := tmpLockPaths(`C:\locks`, testTmpLockWindowsParent, func(string) (string, error) {
		return "", sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("tmpLockPaths error = %v, want %v", err, sentinel)
	}
	if !strings.Contains(err.Error(), "resolve sandbox tmp parent") {
		t.Errorf("tmpLockPaths error = %v, want it to name the resolution step", err)
	}
}

func TestTmpLockPaths_RejectsEmptyInputs(t *testing.T) {
	tests := []struct {
		name      string
		locksDir  string
		parentDir string
	}{
		{name: "empty locks dir", locksDir: "", parentDir: testTmpLockWindowsParent},
		{name: "empty parent", locksDir: `C:\locks`, parentDir: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, err := tmpLockPaths(tt.locksDir, tt.parentDir, resolveTo(testTmpLockWindowsParent, nil)); err == nil {
				t.Fatal("tmpLockPaths accepted empty input")
			}
		})
	}
}
