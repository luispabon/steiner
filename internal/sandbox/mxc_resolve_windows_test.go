//go:build windows

package sandbox

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveMXCWindowsPathExisting(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "proj", "sub")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", dir, err)
	}
	file := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write %q: %v", file, err)
	}

	want, err := resolveMXCWindowsPath(dir)
	if err != nil {
		t.Fatalf("resolve %q: %v", dir, err)
	}
	if err := validateWindowsAbsPath(want); err != nil {
		t.Errorf("resolved %q is not a DOS drive or UNC path: %v", want, err)
	}
	if strings.HasPrefix(want, `\\?\`) {
		t.Errorf("resolved path keeps the extended-length prefix: %q", want)
	}
	requireMXCSameObject(t, dir, want)

	t.Run("trailing separator", func(t *testing.T) {
		got, err := resolveMXCWindowsPath(dir + `\`)
		if err != nil {
			t.Fatalf("resolve %q: %v", dir+`\`, err)
		}
		if got != want {
			t.Errorf("resolve %q = %q, want %q", dir+`\`, got, want)
		}
	})

	t.Run("forward slashes", func(t *testing.T) {
		slashed := strings.ReplaceAll(dir, `\`, "/")
		got, err := resolveMXCWindowsPath(slashed)
		if err != nil {
			t.Fatalf("resolve %q: %v", slashed, err)
		}
		if got != want {
			t.Errorf("resolve %q = %q, want %q", slashed, got, want)
		}
	})

	t.Run("case alias", func(t *testing.T) {
		got, err := resolveMXCWindowsPath(strings.ToUpper(dir))
		if err != nil {
			t.Skipf("uppercase spelling is a different name on this volume: %v", err)
		}
		if got != want {
			t.Errorf("case alias resolved to %q, want %q", got, want)
		}
	})

	t.Run("file", func(t *testing.T) {
		got, err := resolveMXCWindowsPath(file)
		if err != nil {
			t.Fatalf("resolve %q: %v", file, err)
		}
		requireMXCSameObject(t, file, got)
	})
}

func TestResolveMXCWindowsPathMissingDescendant(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "work", "tree")
	if err := os.MkdirAll(existing, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", existing, err)
	}
	base, err := resolveMXCWindowsPath(existing)
	if err != nil {
		t.Fatalf("resolve %q: %v", existing, err)
	}

	missing := filepath.Join(existing, "gone", "deeper")
	got, err := resolveMXCWindowsPath(missing)
	if err != nil {
		t.Fatalf("resolve %q: %v", missing, err)
	}
	if want := base + `\gone\deeper`; got != want {
		t.Errorf("resolve %q = %q, want %q", missing, got, want)
	}
	if err := validateWindowsAbsPath(got); err != nil {
		t.Errorf("resolved %q is not a DOS drive or UNC path: %v", got, err)
	}
}

func TestResolveMXCWindowsPathFileAsParent(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "file.txt")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatalf("write %q: %v", file, err)
	}
	if _, err := resolveMXCWindowsPath(filepath.Join(file, "child")); err == nil {
		t.Fatal("expected an error for a path below a file")
	}
}

func TestResolveMXCWindowsPathRejectsMalformed(t *testing.T) {
	tests := []string{
		"",
		`relative\path`,
		`C:`,
		`C:relative`,
		`\rooted`,
		`C:\a\..\b`,
		`C:\a\.\b`,
		`C:\a\\b`,
		`C:\a\file:stream`,
		`\\server`,
		`\\server\\share`,
		`\\.\pipe\steiner`,
		`\\?\GLOBALROOT\Device\C:`,
		`\\?\Volume{00000000-0000-0000-0000-000000000000}\x`,
	}
	for _, path := range tests {
		t.Run(path, func(t *testing.T) {
			if _, err := resolveMXCWindowsPath(path); err == nil {
				t.Errorf("resolve %q: expected an error", path)
			}
		})
	}
}

func TestResolveMXCWindowsPathRejectsAmbiguousMissingComponents(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"gone.", "gone ", "con", "aux.txt", "bad:stream", "wild*"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(root, name)
			if _, err := resolveMXCWindowsPath(path); err == nil {
				t.Errorf("resolve %q: expected an error", path)
			}
		})
	}
}

func TestResolveMXCWindowsPathAliases(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	sub := filepath.Join(target, "sub")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatalf("mkdir %q: %v", sub, err)
	}
	want, err := resolveMXCWindowsPath(sub)
	if err != nil {
		t.Fatalf("resolve %q: %v", sub, err)
	}

	t.Run("8.3 short name", func(t *testing.T) {
		short := windowsShortPath(t, sub)
		got, err := resolveMXCWindowsPath(short)
		if err != nil {
			t.Fatalf("resolve 8.3 alias %q: %v", short, err)
		}
		if got != want {
			t.Errorf("8.3 alias resolved to %q, want %q", got, want)
		}
	})

	t.Run("junction", func(t *testing.T) {
		link := filepath.Join(root, "link")
		out, err := exec.CommandContext(t.Context(), "cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
		if err != nil {
			t.Skipf("mklink /J unavailable: %v (%s)", err, strings.TrimSpace(string(out)))
		}
		got, err := resolveMXCWindowsPath(filepath.Join(link, "sub"))
		if errors.Is(err, windowsUntrustedMountPoint) {
			t.Skipf("junction traversal is rejected on this Windows configuration: %v", err)
		}
		if err != nil {
			t.Fatalf("resolve junction %q: %v", link, err)
		}
		if got != want {
			t.Errorf("junction alias resolved to %q, want %q", got, want)
		}

		missing, err := resolveMXCWindowsPath(filepath.Join(link, "sub", "gone"))
		if err != nil {
			t.Fatalf("resolve missing descendant through junction %q: %v", link, err)
		}
		if wantMissing := want + `\gone`; missing != wantMissing {
			t.Errorf("missing descendant through junction resolved to %q, want %q", missing, wantMissing)
		}
	})

	t.Run("broken symlink", func(t *testing.T) {
		link := filepath.Join(root, "broken")
		if err := os.Symlink(filepath.Join(root, "absent-target"), link); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}
		if _, err := resolveMXCWindowsPath(filepath.Join(link, "child")); err == nil {
			t.Errorf("resolve %q: expected an error for a broken link", filepath.Join(link, "child"))
		}
	})
}

// requireMXCSameObject fails unless want and got open the same filesystem
// object, so a canonical spelling may differ from the fixture path.
func requireMXCSameObject(t *testing.T, want, got string) {
	t.Helper()
	wantInfo, err := os.Stat(want)
	if err != nil {
		t.Fatalf("stat %q: %v", want, err)
	}
	gotInfo, err := os.Stat(got)
	if err != nil {
		t.Fatalf("stat resolved path %q: %v", got, err)
	}
	if !os.SameFile(wantInfo, gotInfo) {
		t.Errorf("resolved %q to %q, which is a different object", want, got)
	}
}
