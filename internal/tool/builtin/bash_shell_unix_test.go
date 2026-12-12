//go:build !windows

package builtin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// unixProbe returns a probe whose stat succeeds only for existing paths.
func unixProbe(existing ...string) bashProbe {
	return bashProbe{stat: func(path string) error {
		if slices.Contains(existing, path) {
			return nil
		}
		return fs.ErrNotExist
	}}
}

func TestResolvePlatformBashLaunchUnix(t *testing.T) {
	tests := []struct {
		name     string
		override string
		existing []string
		wantPath string
		wantErr  string
	}{
		{
			name:     "default is system bash",
			wantPath: "/bin/bash",
		},
		{
			name:     "existing override",
			override: "/opt/homebrew/bin/bash",
			existing: []string{"/opt/homebrew/bin/bash"},
			wantPath: "/opt/homebrew/bin/bash",
		},
		{
			name:     "relative override",
			override: "bin/bash",
			existing: []string{"bin/bash"},
			wantPath: "bin/bash",
		},
		{
			name:     "missing override",
			override: "/nope/bash",
			wantErr:  `bash not found at "/nope/bash" (shell.bash_path)`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			launch, err := resolvePlatformBashLaunch(tt.override, unixProbe(tt.existing...))
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("resolvePlatformBashLaunch: %v", err)
			}
			if launch.Path != tt.wantPath {
				t.Errorf("Path = %q, want %q", launch.Path, tt.wantPath)
			}
			if want := []string{"--norc", "--noprofile"}; !slices.Equal(launch.Args, want) {
				t.Errorf("Args = %q, want %q", launch.Args, want)
			}
			if launch.Env != nil {
				t.Errorf("Env = %q, want nil to inherit", launch.Env)
			}
		})
	}
}

func TestResolveBashLaunchUnixReadsRealFilesystem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bash")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatalf("write fake bash: %v", err)
	}
	launch, err := resolveBashLaunch(path)
	if err != nil {
		t.Fatalf("resolveBashLaunch: %v", err)
	}
	if launch.Path != path {
		t.Errorf("Path = %q, want %q", launch.Path, path)
	}
	if launch.Env != nil {
		t.Errorf("Env = %q, want nil to inherit", launch.Env)
	}

	missing := filepath.Join(t.TempDir(), "absent-bash")
	if _, err := resolveBashLaunch(missing); err == nil {
		t.Fatal("resolveBashLaunch of a missing override succeeded")
	}
}

func TestResolveBashLaunchInfoUnixRejectsDirectoryOverride(t *testing.T) {
	dir := t.TempDir()
	_, err := ResolveBashLaunchInfo(dir)
	if !errors.Is(err, errBashPathDirectory) {
		t.Fatalf("error = %v, want errBashPathDirectory identity", err)
	}
}

func TestResolveBashLaunchInfoUnix(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bash")
	if err := os.WriteFile(path, nil, 0o700); err != nil {
		t.Fatalf("write fake bash: %v", err)
	}
	missing := filepath.Join(dir, "absent-bash")
	// A Git-shaped path still reports no root off Windows.
	gitShaped := filepath.Join(dir, "Git", "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(gitShaped), 0o700); err != nil {
		t.Fatalf("create Git-shaped dir: %v", err)
	}
	if err := os.WriteFile(gitShaped, nil, 0o700); err != nil {
		t.Fatalf("write Git-shaped bash: %v", err)
	}

	tests := []struct {
		name     string
		override string
		wantPath string
		wantErr  string
	}{
		{
			name:     "default is system bash",
			wantPath: "/bin/bash",
		},
		{
			name:     "existing override",
			override: path,
			wantPath: path,
		},
		{
			name:     "Git layout has no root off Windows",
			override: gitShaped,
			wantPath: gitShaped,
		},
		{
			name:     "missing override",
			override: missing,
			wantErr:  fmt.Sprintf("bash not found at %q (shell.bash_path)", missing),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := ResolveBashLaunchInfo(tt.override)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				if info != (BashLaunchInfo{}) {
					t.Errorf("info = %+v, want zero on error", info)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveBashLaunchInfo: %v", err)
			}
			if info.Path != tt.wantPath {
				t.Errorf("Path = %q, want %q", info.Path, tt.wantPath)
			}
			if info.GitRoot != "" {
				t.Errorf("GitRoot = %q, want empty off Windows", info.GitRoot)
			}
		})
	}
}

func TestResolveBashLaunchUnixRejectsDirectoryOverride(t *testing.T) {
	dir := t.TempDir()
	_, err := resolveBashLaunch(dir)
	want := fmt.Sprintf("bash not found at %q (shell.bash_path): is a directory", dir)
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}
