package config

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// launcherYAML renders a sandbox block with the launcher path quoted, keeping
// Windows backslashes intact.
func launcherYAML(path string) string {
	return fmt.Sprintf("sandbox:\n  windows_launcher_path: %s\n", strconv.Quote(path))
}

func TestWindowsLauncherPathDefaultEmpty(t *testing.T) {
	tempDir := t.TempDir()
	homeDir := filepath.Join(tempDir, "home")
	workDir := filepath.Join(tempDir, "work")
	mustMkdirAll(t, filepath.Join(homeDir, ".config", "steiner"))
	mustMkdirAll(t, filepath.Join(workDir, ".steiner"))

	cfg, err := loadTrusted(LoadOptions{HomeDir: homeDir, WorkingDir: workDir, Env: map[string]string{}})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Sandbox.WindowsLauncherPath != "" {
		t.Fatalf("sandbox.windows_launcher_path = %q, want empty", cfg.Sandbox.WindowsLauncherPath)
	}
}

func TestLoadWindowsLauncherPathPrecedence(t *testing.T) {
	tests := []struct {
		name    string
		global  bool
		project bool
		setFlag bool
	}{
		{name: "global file", global: true},
		{name: "project overrides global", global: true, project: true},
		{name: "set overrides project", global: true, project: true, setFlag: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			homeDir := filepath.Join(tempDir, "home")
			workDir := filepath.Join(tempDir, "work")
			mustMkdirAll(t, filepath.Join(homeDir, ".config", "steiner"))
			mustMkdirAll(t, filepath.Join(workDir, ".steiner"))

			globalPath := filepath.Join(tempDir, "global", "wxc-exec.exe")
			projectPath := filepath.Join(tempDir, "project", "wxc-exec.exe")
			setPath := filepath.Join(tempDir, "set", "wxc-exec.exe")
			want := ""
			if tt.global {
				writeFile(t, filepath.Join(homeDir, ".config", "steiner", "config.yaml"), launcherYAML(globalPath))
				want = globalPath
			}
			if tt.project {
				writeFile(t, filepath.Join(workDir, ".steiner", "config.yaml"), launcherYAML(projectPath))
				want = projectPath
			}
			var set []string
			if tt.setFlag {
				set = []string{"sandbox.windows_launcher_path=" + setPath}
				want = setPath
			}

			cfg, err := loadTrusted(LoadOptions{
				HomeDir:    homeDir,
				WorkingDir: workDir,
				Env:        map[string]string{},
				CLI:        CLIOverrides{Set: set},
			})
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			if got := cfg.Sandbox.WindowsLauncherPath; got != want {
				t.Fatalf("sandbox.windows_launcher_path = %q, want %q", got, want)
			}
		})
	}
}

// TestLoadWindowsLauncherPathTildeExpansion confirms expandHomePath is applied
// beside the host-mount paths, so a `~/mxc/wxc-exec.exe` value resolves against
// the home directory instead of reaching the launcher lookup as a literal
// tilde path.
func TestLoadWindowsLauncherPathTildeExpansion(t *testing.T) {
	tempDir := t.TempDir()
	homeDir := filepath.Join(tempDir, "home")
	workDir := filepath.Join(tempDir, "work")
	mustMkdirAll(t, filepath.Join(homeDir, ".config", "steiner"))
	mustMkdirAll(t, filepath.Join(workDir, ".steiner"))
	writeFile(t, filepath.Join(homeDir, ".config", "steiner", "config.yaml"), launcherYAML("~/mxc/wxc-exec.exe"))

	cfg, err := loadTrusted(LoadOptions{HomeDir: homeDir, WorkingDir: workDir, Env: map[string]string{}})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	want := filepath.Join(homeDir, "mxc", "wxc-exec.exe")
	if cfg.Sandbox.WindowsLauncherPath != want {
		t.Fatalf("sandbox.windows_launcher_path = %q, want %q", cfg.Sandbox.WindowsLauncherPath, want)
	}
}

// TestLoadWindowsLauncherPathWindowsForm confirms a drive path loads on every
// host: the field targets Windows, so a config written for a Windows machine
// must not fail validation elsewhere.
func TestLoadWindowsLauncherPathWindowsForm(t *testing.T) {
	tempDir := t.TempDir()
	homeDir := filepath.Join(tempDir, "home")
	workDir := filepath.Join(tempDir, "work")
	mustMkdirAll(t, filepath.Join(homeDir, ".config", "steiner"))
	mustMkdirAll(t, filepath.Join(workDir, ".steiner"))
	const launcher = `C:\tools\mxc\wxc-exec.exe`
	writeFile(t, filepath.Join(homeDir, ".config", "steiner", "config.yaml"), launcherYAML(launcher))

	cfg, err := loadTrusted(LoadOptions{HomeDir: homeDir, WorkingDir: workDir, Env: map[string]string{}})
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.Sandbox.WindowsLauncherPath != launcher {
		t.Fatalf("sandbox.windows_launcher_path = %q, want %q", cfg.Sandbox.WindowsLauncherPath, launcher)
	}
}

func TestLoadRejectsRelativeWindowsLauncherPath(t *testing.T) {
	tests := []struct {
		name    string
		global  string
		project string
		set     []string
	}{
		{name: "global file", global: "tools/wxc-exec.exe"},
		{name: "project file", project: "tools/wxc-exec.exe"},
		{name: "set assignment", set: []string{"sandbox.windows_launcher_path=tools/wxc-exec.exe"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			homeDir := filepath.Join(tempDir, "home")
			workDir := filepath.Join(tempDir, "work")
			mustMkdirAll(t, filepath.Join(homeDir, ".config", "steiner"))
			mustMkdirAll(t, filepath.Join(workDir, ".steiner"))
			if tt.global != "" {
				writeFile(t, filepath.Join(homeDir, ".config", "steiner", "config.yaml"), launcherYAML(tt.global))
			}
			if tt.project != "" {
				writeFile(t, filepath.Join(workDir, ".steiner", "config.yaml"), launcherYAML(tt.project))
			}

			_, err := loadTrusted(LoadOptions{
				HomeDir:    homeDir,
				WorkingDir: workDir,
				Env:        map[string]string{},
				CLI:        CLIOverrides{Set: tt.set},
			})
			if err == nil || !strings.Contains(err.Error(), "sandbox.windows_launcher_path must be an absolute path") {
				t.Fatalf("Load() error = %v, want relative sandbox.windows_launcher_path rejection", err)
			}
		})
	}
}

// TestWindowsLauncherPathIsSecurityRelevant confirms the existing `sandbox`
// security pattern already covers the locator field, so a project layer that
// points the launcher elsewhere is flagged in the trust dialog.
func TestWindowsLauncherPathIsSecurityRelevant(t *testing.T) {
	if !isSecurityPath([]string{"sandbox", "windows_launcher_path"}) {
		t.Fatal("isSecurityPath(sandbox.windows_launcher_path) = false, want true")
	}

	home, work := t.TempDir(), t.TempDir()
	mustMkdirAll(t, filepath.Join(work, ".steiner"))
	writeFile(t, filepath.Join(work, ".steiner", "config.yaml"), launcherYAML("/opt/mxc/wxc-exec.exe"))

	inspection, err := InspectProject(inspectOptions(home, work))
	if err != nil {
		t.Fatalf("InspectProject: %v", err)
	}
	want := FieldChange{Path: "sandbox.windows_launcher_path", Before: `""`, After: `"/opt/mxc/wxc-exec.exe"`, Security: true}
	if len(inspection.Changes) != 1 || inspection.Changes[0] != want {
		t.Fatalf("Changes = %+v, want [%+v]", inspection.Changes, want)
	}
}
