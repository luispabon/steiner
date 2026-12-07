package config

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// nativeBashPath returns a native absolute path that need not exist, so tests
// exercise the same config on every platform.
func nativeBashPath(t *testing.T, name string) string {
	t.Helper()
	return filepath.Join(t.TempDir(), name)
}

// shellYAML renders a shell block with path quoted, keeping Windows
// backslashes intact.
func shellYAML(path string) string {
	return fmt.Sprintf("shell:\n  bash_path: %s\n", strconv.Quote(path))
}

func TestApplyShellPatch(t *testing.T) {
	tests := []struct {
		name    string
		initial ShellConfig
		patch   shellPatch
		want    ShellConfig
	}{
		{name: "unset leaves the default", initial: ShellConfig{}, patch: shellPatch{}, want: ShellConfig{}},
		{name: "sets bash_path", initial: ShellConfig{}, patch: shellPatch{BashPath: stringPtr("/opt/git/bin/bash")}, want: ShellConfig{BashPath: "/opt/git/bin/bash"}},
		{name: "explicit empty clears an earlier layer", initial: ShellConfig{BashPath: "/bin/bash"}, patch: shellPatch{BashPath: stringPtr("")}, want: ShellConfig{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dst := tt.initial
			applyShellPatch(&dst, &tt.patch)
			if dst != tt.want {
				t.Fatalf("applyShellPatch() = %#v, want %#v", dst, tt.want)
			}
		})
	}
}

func TestLoadShellBashPath(t *testing.T) {
	tests := []struct {
		name    string
		global  bool
		project bool
		setFlag bool
	}{
		{name: "empty default"},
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

			globalPath := filepath.Join(tempDir, "global", "bash")
			projectPath := filepath.Join(tempDir, "project", "usr", "bin", "bash.exe")
			setPath := filepath.Join(tempDir, "set", "bash")
			want := ""
			if tt.global {
				writeFile(t, filepath.Join(homeDir, ".config", "steiner", "config.yaml"), shellYAML(globalPath))
				want = globalPath
			}
			if tt.project {
				writeFile(t, filepath.Join(workDir, ".steiner", "config.yaml"), shellYAML(projectPath))
				want = projectPath
			}
			var set []string
			if tt.setFlag {
				set = []string{"shell.bash_path=" + setPath}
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
			if got := cfg.Shell.BashPath; got != want {
				t.Fatalf("shell.bash_path = %q, want %q", got, want)
			}
		})
	}
}

func TestValidateShellConfig(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		wantErr string
	}{
		{name: "empty uses platform default", path: ""},
		{name: "absolute path accepted", path: nativeBashPath(t, "bash")},
		{name: "relative path rejected", path: "bin/bash", wantErr: "shell.bash_path must be an absolute path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var problems validationProblems
			validateShellConfig(&problems, ShellConfig{BashPath: tt.path})
			if tt.wantErr == "" {
				if len(problems.messages) != 0 {
					t.Fatalf("validateShellConfig(%q) problems = %v, want none", tt.path, problems.messages)
				}
				return
			}
			if len(problems.messages) != 1 || problems.messages[0] != tt.wantErr {
				t.Fatalf("validateShellConfig(%q) problems = %v, want [%q]", tt.path, problems.messages, tt.wantErr)
			}
		})
	}
}

func TestLoadRejectsRelativeShellBashPath(t *testing.T) {
	tests := []struct {
		name    string
		global  string
		project string
		set     []string
	}{
		{name: "global file", global: "bin/bash"},
		{name: "project file", project: "bin/bash"},
		{name: "set assignment", set: []string{"shell.bash_path=bin/bash"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tempDir := t.TempDir()
			homeDir := filepath.Join(tempDir, "home")
			workDir := filepath.Join(tempDir, "work")
			mustMkdirAll(t, filepath.Join(homeDir, ".config", "steiner"))
			mustMkdirAll(t, filepath.Join(workDir, ".steiner"))
			if tt.global != "" {
				writeFile(t, filepath.Join(homeDir, ".config", "steiner", "config.yaml"), shellYAML(tt.global))
			}
			if tt.project != "" {
				writeFile(t, filepath.Join(workDir, ".steiner", "config.yaml"), shellYAML(tt.project))
			}

			_, err := loadTrusted(LoadOptions{
				HomeDir:    homeDir,
				WorkingDir: workDir,
				Env:        map[string]string{},
				CLI:        CLIOverrides{Set: tt.set},
			})
			if err == nil || !strings.Contains(err.Error(), "shell.bash_path must be an absolute path") {
				t.Fatalf("Load() error = %v, want relative shell.bash_path rejection", err)
			}
		})
	}
}

func TestShellBashPathIsSecurityRelevant(t *testing.T) {
	if !isSecurityPath([]string{"shell", "bash_path"}) {
		t.Fatal("isSecurityPath(shell.bash_path) = false, want true")
	}

	home, work := t.TempDir(), t.TempDir()
	mustMkdirAll(t, filepath.Join(work, ".steiner"))
	writeFile(t, filepath.Join(work, ".steiner", "config.yaml"), "shell:\n  bash_path: /opt/git/bin/bash\n")

	inspection, err := InspectProject(inspectOptions(home, work))
	if err != nil {
		t.Fatalf("InspectProject: %v", err)
	}
	want := FieldChange{Path: "shell.bash_path", Before: `""`, After: `"/opt/git/bin/bash"`, Security: true}
	if len(inspection.Changes) != 1 || inspection.Changes[0] != want {
		t.Fatalf("Changes = %+v, want [%+v]", inspection.Changes, want)
	}
}
