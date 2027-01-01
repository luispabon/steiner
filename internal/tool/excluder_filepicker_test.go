package tool

import (
	"path/filepath"
	"slices"
	"testing"
)

// TestFilePickerExcluder_SteinerStateDirsHidden proves the file picker keeps
// project metadata under .steiner pickable while every generated .steiner
// subdirectory in FilePickerExcludePaths stays hidden, even though the
// force-include list would otherwise surface it.
func TestFilePickerExcluder_SteinerStateDirsHidden(t *testing.T) {
	ws := t.TempDir()
	ex := NewWorkspaceExcluderWithIncludes(ws, FilePickerExcludePaths, nil, FilePickerAlwaysInclude)

	stateDirs := []string{
		".steiner/tmp",
		".steiner/worktrees",
		".steiner/home",
		".steiner/wt",
		".steiner/oneshot",
		".steiner/traces",
		".steiner/sessions",
	}
	var cases []workspaceExcludeCase
	for _, dir := range stateDirs {
		if !slices.Contains(FilePickerExcludePaths, dir) {
			t.Errorf("FilePickerExcludePaths is missing %q", dir)
		}
		cases = append(cases,
			workspaceExcludeCase{path: filepath.Join(ws, filepath.FromSlash(dir)), isDir: true, want: true},
			workspaceExcludeCase{path: filepath.Join(ws, filepath.FromSlash(dir), "state.json"), want: true},
		)
	}
	cases = append(cases,
		workspaceExcludeCase{path: filepath.Join(ws, ".steiner"), isDir: true, want: false},
		workspaceExcludeCase{path: filepath.Join(ws, ".steiner", "config.yaml"), want: false},
		workspaceExcludeCase{path: filepath.Join(ws, ".steiner", "plans", "p.md"), want: false},
		workspaceExcludeCase{path: filepath.Join(ws, ".steiner", "security", "review.md"), want: false},
		workspaceExcludeCase{path: filepath.Join(ws, "src", ".steiner", "plans", "p.md"), want: false},
		workspaceExcludeCase{path: filepath.Join(ws, ".steiner", "tmpfile"), want: false},
		workspaceExcludeCase{path: filepath.Join(ws, "src", "main.go"), want: false},
	)
	runWorkspaceExcludeCases(t, ex, cases)
}
