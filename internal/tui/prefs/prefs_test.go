package prefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setUserHome points configDir at dir on every platform. Tests cannot redirect
// HOME: os.UserHomeDir reads %USERPROFILE% on Windows.
func setUserHome(t *testing.T, dir string) {
	t.Helper()
	old := userHomeDir
	userHomeDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() {
		userHomeDir = old
	})
}

// prefsTempFiles returns the names in dir that are fsatomic temp files for
// prefs.yaml. fsatomic names them .tmp-prefs.yaml-<random>.
func prefsTempFiles(dir string) ([]string, error) {
	const prefix = ".tmp-prefs.yaml-"
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			names = append(names, entry.Name())
		}
	}
	return names, nil
}

func TestDefaultPrefs(t *testing.T) {
	p := DefaultPrefs()
	if p.Accent != "amber" {
		t.Errorf("DefaultPrefs().Accent = %q, want %q", p.Accent, "amber")
	}
	if !p.ShowThinking {
		t.Errorf("DefaultPrefs().ShowThinking = %v, want %v", p.ShowThinking, true)
	}
	if p.SidebarPosition != "left" {
		t.Errorf("DefaultPrefs().SidebarPosition = %q, want %q", p.SidebarPosition, "left")
	}
	if p.HideReleaseNotes {
		t.Errorf("DefaultPrefs().HideReleaseNotes = %v, want %v", p.HideReleaseNotes, false)
	}
	if p.SidebarBG != "" || p.ContentBG != "" {
		t.Fatalf("DefaultPrefs() background fields = %q, %q, want empty unresolved values", p.SidebarBG, p.ContentBG)
	}
}

func TestLoadDefaultsWhenFileMissing(t *testing.T) {
	setUserHome(t, t.TempDir())
	p, err := Load()
	if err != nil {
		t.Fatalf("Load() = _, %v; want no error for missing file", err)
	}
	if p != DefaultPrefs() {
		t.Fatalf("Load() = %#v, want %#v", p, DefaultPrefs())
	}
}

func TestLoadReturnsDefaultsOnBadYAML(t *testing.T) {
	dir := t.TempDir()
	setUserHome(t, dir)
	cfgDir := filepath.Join(dir, ".config", "steiner")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "prefs.yaml"), []byte("invalid: yaml: ["), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load()
	if err == nil {
		t.Fatal("Load() expected error for malformed YAML")
	}
	if p != DefaultPrefs() {
		t.Fatalf("Load() = %#v, want %#v", p, DefaultPrefs())
	}
}

func TestLoadReturnsDefaultsOnReadError(t *testing.T) {
	dir := t.TempDir()
	setUserHome(t, dir)
	prefsPath := filepath.Join(dir, ".config", "steiner", "prefs.yaml")
	if err := os.MkdirAll(prefsPath, 0o700); err != nil {
		t.Fatal(err)
	}
	// A non-empty directory makes the read fail on every platform.
	if err := os.WriteFile(filepath.Join(prefsPath, "dummy"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load()
	if err == nil {
		t.Fatal("Load() expected error when prefs.yaml is a directory")
	}
	if os.IsNotExist(err) {
		t.Fatalf("Load() error = %v, want a non-NotExist read error", err)
	}
	if p != DefaultPrefs() {
		t.Fatalf("Load() = %#v, want %#v on read error", p, DefaultPrefs())
	}
}

func TestLoadReturnsDefaultsWhenConfigPathFails(t *testing.T) {
	old := userHomeDir
	userHomeDir = func() (string, error) { return "", errors.New("home unavailable") }
	t.Cleanup(func() {
		userHomeDir = old
	})
	p, err := Load()
	if err == nil {
		t.Fatal("Load() expected error when configPath fails")
	}
	if !strings.Contains(err.Error(), "home unavailable") {
		t.Fatalf("Load() error = %v, want the userHomeDir failure", err)
	}
	if p != DefaultPrefs() {
		t.Fatalf("Load() = %#v, want %#v when configPath fails", p, DefaultPrefs())
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	setUserHome(t, dir)
	p := Prefs{Accent: "mint", ShowThinking: false, SidebarPosition: "right", SidebarBG: "#112233", ContentBG: "#445566"}
	if err := Save(p); err != nil {
		t.Fatalf("Save() = %v", err)
	}
	got, err := Load()
	if err != nil {
		t.Fatalf("Load() = _, %v", err)
	}
	if got != p {
		t.Fatalf("round-trip = %#v, want %#v", got, p)
	}

	cfgDir := filepath.Join(dir, ".config", "steiner")
	entries, err := os.ReadDir(cfgDir)
	if err != nil {
		t.Fatalf("ReadDir config dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "prefs.yaml" {
		t.Errorf("config dir contents: got %v, want [prefs.yaml]", entries)
	}
}

func TestSetAccentPreservesOtherPrefs(t *testing.T) {
	dir := t.TempDir()
	setUserHome(t, dir)
	initial := Prefs{
		Accent:          "mint",
		ShowThinking:    true,
		SidebarPosition: "right",
		SidebarBG:       "#112233",
		ContentBG:       "#445566",
	}
	if err := Save(initial); err != nil {
		t.Fatalf("Save() = %v", err)
	}

	if err := SetAccent("purple"); err != nil {
		t.Fatalf("SetAccent() = %v", err)
	}
	got, err := Load()
	if err != nil {
		t.Fatalf("Load() = _, %v", err)
	}
	want := initial
	want.Accent = "purple"
	if got != want {
		t.Fatalf("Load() = %#v, want %#v", got, want)
	}
}

func TestSetShowThinkingPreservesOtherPrefs(t *testing.T) {
	dir := t.TempDir()
	setUserHome(t, dir)
	initial := Prefs{
		Accent:          "mint",
		ShowThinking:    true,
		SidebarPosition: "right",
		SidebarBG:       "#112233",
		ContentBG:       "#445566",
	}
	if err := Save(initial); err != nil {
		t.Fatalf("Save() = %v", err)
	}

	if err := SetShowThinking(false); err != nil {
		t.Fatalf("SetShowThinking() = %v", err)
	}
	got, err := Load()
	if err != nil {
		t.Fatalf("Load() = _, %v", err)
	}
	want := initial
	want.ShowThinking = false
	if got != want {
		t.Fatalf("Load() = %#v, want %#v", got, want)
	}
}

func TestLoadRejectsInvalidBackground(t *testing.T) {
	dir := t.TempDir()
	setUserHome(t, dir)
	cfgDir := filepath.Join(dir, ".config", "steiner")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "prefs.yaml"), []byte("sidebar_bg: \"red\"\\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(); err == nil {
		t.Fatal("Load() accepted invalid sidebar_bg")
	}
}

func TestSaveRejectsInvalidBackground(t *testing.T) {
	if err := Save(Prefs{SidebarBG: "#12345"}); err == nil {
		t.Fatal("Save() accepted invalid sidebar_bg")
	}
}

func TestLoadCanonicalizesBackground(t *testing.T) {
	dir := t.TempDir()
	setUserHome(t, dir)
	cfgDir := filepath.Join(dir, ".config", "steiner")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "prefs.yaml"), []byte("sidebar_bg: \"#AABBCC\"\ncontent_bg: \"#DDeeFF\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if p.SidebarBG != "#aabbcc" || p.ContentBG != "#ddeeff" {
		t.Fatalf("canonical backgrounds = %q, %q", p.SidebarBG, p.ContentBG)
	}
}

func TestSaveCreatesDirectories(t *testing.T) {
	dir := t.TempDir()
	setUserHome(t, dir)
	p := Prefs{Accent: "cyan", ShowThinking: true}
	if err := Save(p); err != nil {
		t.Fatalf("Save() = %v", err)
	}
	cfgDir := filepath.Join(dir, ".config", "steiner")
	if _, err := os.Stat(cfgDir); err != nil {
		t.Fatalf("config dir was not created at %s: %v", cfgDir, err)
	}

	cfgPath := filepath.Join(cfgDir, "prefs.yaml")
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		t.Fatalf("prefs.yaml was not created at %s", cfgPath)
	} else if err != nil {
		t.Fatalf("stat prefs.yaml: %v", err)
	}
}

func TestPrefsTempFilesDetectsLeftover(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"prefs.yaml", "prefs.yaml.bak"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	leftover := ".tmp-prefs.yaml-123456"
	if err := os.WriteFile(filepath.Join(dir, leftover), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := prefsTempFiles(dir)
	if err != nil {
		t.Fatalf("prefsTempFiles() = _, %v", err)
	}
	if len(got) != 1 || got[0] != leftover {
		t.Fatalf("prefsTempFiles() = %v, want [%s]", got, leftover)
	}
}

// TestSaveReplacesPrefsSymlink pins that Save replaces a symlinked prefs.yaml
// instead of writing through the link, matching the previous temp-and-rename
// code.
func TestSaveReplacesPrefsSymlink(t *testing.T) {
	home := t.TempDir()
	setUserHome(t, home)
	cfgDir := filepath.Join(home, ".config", "steiner")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "dotfiles-prefs.yaml")
	const targetContent = "accent: mint\n"
	if err := os.WriteFile(target, []byte(targetContent), 0o600); err != nil {
		t.Fatal(err)
	}
	prefsPath := filepath.Join(cfgDir, "prefs.yaml")
	if err := os.Symlink(target, prefsPath); err != nil {
		// Windows needs developer mode or elevation to create symlinks.
		t.Skipf("symlinks unsupported: %v", err)
	}

	if err := Save(Prefs{Accent: "purple", ShowThinking: true}); err != nil {
		t.Fatalf("Save() = %v", err)
	}

	info, err := os.Lstat(prefsPath)
	if err != nil {
		t.Fatalf("lstat %s: %v", prefsPath, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		t.Errorf("prefs.yaml is still a symlink, so Save wrote through the link")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != targetContent {
		t.Errorf("link target = %q, %v; want it untouched", got, err)
	}
	p, err := Load()
	if err != nil {
		t.Fatalf("Load() = _, %v", err)
	}
	if p.Accent != "purple" {
		t.Errorf("Load().Accent = %q, want %q", p.Accent, "purple")
	}
}

func TestSaveErrorPaths(t *testing.T) {
	tests := []struct {
		name           string
		setup          func(homeDir string) error
		wantSaveError  bool
		wantLoadError  bool
		checkTempFiles func(t *testing.T, cfgDir string)
	}{
		{
			name: "userHomeDir_returns_error",
			setup: func(_ string) error {
				return nil
			},
			wantSaveError:  true,
			wantLoadError:  true,
			checkTempFiles: nil,
		},
		{
			name: "config_dir_path_is_regular_file",
			setup: func(homeDir string) error {
				cfgDir := filepath.Join(homeDir, ".config", "steiner")
				if err := os.MkdirAll(filepath.Dir(cfgDir), 0o700); err != nil {
					return err
				}
				return os.WriteFile(cfgDir, []byte{}, 0o600)
			},
			wantSaveError: true,
			wantLoadError: wantLoadErrorWhenConfigDirIsFile,
		},
		{
			name: "prefs_yaml_path_is_nonempty_directory",
			setup: func(homeDir string) error {
				cfgDir := filepath.Join(homeDir, ".config", "steiner")
				if err := os.MkdirAll(cfgDir, 0o700); err != nil {
					return err
				}
				prefsPath := filepath.Join(cfgDir, "prefs.yaml")
				if err := os.Mkdir(prefsPath, 0o700); err != nil {
					return err
				}
				return os.WriteFile(filepath.Join(prefsPath, "dummy"), []byte("data"), 0o600)
			},
			wantSaveError: true,
			wantLoadError: true,
			checkTempFiles: func(t *testing.T, cfgDir string) {
				t.Helper()
				leftovers, err := prefsTempFiles(cfgDir)
				if err != nil {
					t.Fatalf("list prefs temp files: %v", err)
				}
				if len(leftovers) > 0 {
					t.Errorf("found stray temp files: %v", leftovers)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			homeDir := t.TempDir()
			setUserHome(t, homeDir)

			if tt.name == "userHomeDir_returns_error" {
				oldUserHomeDir := userHomeDir
				t.Cleanup(func() {
					userHomeDir = oldUserHomeDir
				})
				userHomeDir = func() (string, error) {
					return "", errors.New("mock home dir error")
				}
			}

			if tt.setup != nil {
				if err := tt.setup(homeDir); err != nil {
					t.Fatalf("setup failed: %v", err)
				}
			}

			p := Prefs{Accent: "purple", ShowThinking: true, SidebarPosition: "left"}

			saveErr := Save(p)
			if (saveErr == nil) == tt.wantSaveError {
				if tt.wantSaveError {
					t.Errorf("Save() expected error, got nil")
				} else {
					t.Errorf("Save() unexpected error: %v", saveErr)
				}
			}

			loadVal, loadErr := Load()
			if (loadErr == nil) == tt.wantLoadError {
				if tt.wantLoadError {
					t.Errorf("Load() expected error, got nil")
				} else {
					t.Errorf("Load() unexpected error: %v", loadErr)
				}
			}
			if tt.wantLoadError && loadVal != DefaultPrefs() {
				t.Errorf("Load() = %#v, want %#v on error", loadVal, DefaultPrefs())
			}

			if tt.checkTempFiles != nil && tt.setup != nil {
				cfgDir := filepath.Join(homeDir, ".config", "steiner")
				tt.checkTempFiles(t, cfgDir)
			}
		})
	}
}
