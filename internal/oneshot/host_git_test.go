package oneshot

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostGitEnvAppendsOverridesAndDeduplicates(t *testing.T) {
	base := []string{"PATH=/bin", "GIT_CONFIG_COUNT=01", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=Tester", "PATH=/usr/bin", "GIT_COMMON_DIR=/inherited"}
	got := HostGitEnv("/actual/common", base)
	values := make(map[string]string)
	for _, entry := range got {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			t.Fatalf("invalid env entry %q", entry)
		}
		if _, exists := values[key]; exists {
			t.Fatalf("duplicate environment key %q", key)
		}
		values[key] = value
	}
	if values["PATH"] != "/usr/bin" || values["GIT_COMMON_DIR"] != "/actual/common" {
		t.Fatalf("PATH/common dir = %q/%q", values["PATH"], values["GIT_COMMON_DIR"])
	}
	if values["GIT_CONFIG_COUNT"] != "3" || values["GIT_CONFIG_KEY_0"] != "user.name" || values["GIT_CONFIG_VALUE_0"] != "Tester" {
		t.Fatalf("inherited config was not preserved: %#v", values)
	}
	if values["GIT_CONFIG_KEY_1"] != "core.hooksPath" || values["GIT_CONFIG_VALUE_1"] != os.DevNull || values["GIT_CONFIG_KEY_2"] != "core.fsmonitor" || values["GIT_CONFIG_VALUE_2"] != "false" {
		t.Fatalf("hardening config missing: %#v", values)
	}
	withoutPin := HostGitEnv("", got)
	for _, entry := range withoutPin {
		if strings.HasPrefix(entry, "GIT_COMMON_DIR=") {
			t.Fatalf("unexpected common dir pin: %q", entry)
		}
	}
}

func TestHostGitContextDisablesHooksAndFsmonitor(t *testing.T) {
	root := setupLocalGitRepo(t)
	base := append(os.Environ(), "GIT_CONFIG_COUNT=0")
	ctx := WithHostGitEnv(context.Background(), HostGitEnv("", base))
	for _, key := range []string{"core.hooksPath", "core.fsmonitor"} {
		got, err := gitOutput(ctx, root, "config", "--get", key)
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		want := "false"
		if key == "core.hooksPath" {
			want = os.DevNull
		}
		if strings.TrimSpace(got) != want {
			t.Errorf("%s = %q, want %q", key, strings.TrimSpace(got), want)
		}
	}
}

func TestResolveGitDirsIgnoresInheritedCommonDirPin(t *testing.T) {
	root := setupLocalGitRepo(t)
	worktree, err := ProvisionWorktree(context.Background(), root, RunIdentity{ID: "resolve123", Slug: "resolve"})
	if err != nil {
		t.Fatalf("ProvisionWorktree: %v", err)
	}
	t.Cleanup(func() {
		_ = CleanupWorktree(context.Background(), root, RunIdentity{ID: "resolve123", Slug: "resolve"})
	})
	actualCommon := filepath.Join(root, ".git")
	falsePin := filepath.Join(t.TempDir(), "unrelated-common")
	ctx := WithHostGitEnv(context.Background(), HostGitEnv(falsePin, os.Environ()))
	rootCommon, err := ResolveCommonDir(ctx, root)
	if err != nil {
		t.Fatalf("ResolveCommonDir: %v", err)
	}
	gitDir, commonDir, err := ResolveWorktreeGitDirs(ctx, worktree.Path)
	if err != nil {
		t.Fatalf("ResolveWorktreeGitDirs: %v", err)
	}
	requireSamePath(t, "root common dir", rootCommon, actualCommon)
	requireSamePath(t, "worktree common dir", commonDir, actualCommon)
	if gitDir == commonDir {
		t.Fatalf("worktree git dir %q unexpectedly equals common dir", gitDir)
	}
}

func TestSameGitDir(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	tests := []struct {
		name string
		a    string
		b    string
		want bool
	}{
		{name: "equal strings", a: dir, b: dir, want: true},
		{name: "different directories", a: dir, b: other, want: false},
		{name: "one missing path", a: dir, b: filepath.Join(dir, "missing"), want: false},
		{name: "both missing paths", a: filepath.Join(dir, "missing"), b: filepath.Join(other, "missing"), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sameGitDir(tt.a, tt.b); got != tt.want {
				t.Fatalf("sameGitDir(%q, %q) = %t, want %t", tt.a, tt.b, got, tt.want)
			}
		})
	}

	t.Run("symlinked spelling", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(dir, link); err != nil {
			t.Skipf("create symlink: %v", err)
		}
		if !sameGitDir(dir, link) {
			t.Fatalf("sameGitDir(%q, %q) = false, want true", dir, link)
		}
	})
}

// requireSamePath asserts got and want name the same filesystem entry. Git
// reports realpaths, so a Windows TempDir in 8.3 short form (C:\Users\RUNNER~1)
// never matches the short path as a string.
func requireSamePath(t *testing.T, label, got, want string) {
	t.Helper()
	gotInfo, gotErr := os.Stat(got)
	wantInfo, wantErr := os.Stat(want)
	if gotErr != nil || wantErr != nil {
		t.Fatalf("%s: stat %q: %v; stat %q: %v", label, got, gotErr, want, wantErr)
	}
	if !os.SameFile(gotInfo, wantInfo) {
		t.Fatalf("%s = %q, want same filesystem entry as %q", label, got, want)
	}
}

func TestHostGitEnvMalformedCountFallsBackDeterministically(t *testing.T) {
	for _, count := range []string{"bad", "-1", "18446744073709551615"} {
		got := HostGitEnv("", []string{"GIT_CONFIG_COUNT=" + count})
		values := make(map[string]string)
		for _, entry := range got {
			key, value, _ := strings.Cut(entry, "=")
			values[key] = value
		}
		if values["GIT_CONFIG_COUNT"] != "2" || values["GIT_CONFIG_KEY_0"] != "core.hooksPath" || values["GIT_CONFIG_KEY_1"] != "core.fsmonitor" {
			t.Errorf("count %q fallback env = %#v", count, values)
		}
	}
}
