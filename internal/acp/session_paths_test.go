package acp

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestCanonicalExistingAbsDirs(t *testing.T) {
	base := mustEvalSymlinks(t, t.TempDir())
	root := mustMkdir(t, filepath.Join(base, "root"))
	alias := filepath.Join(base, "alias")
	mustSymlink(t, root, alias)
	file := mustWriteFile(t, filepath.Join(base, "file.txt"), "x\n")

	got, err := canonicalExistingAbsDirs([]string{root, alias, root}, canonicalPathOptions{label: "dir"})
	if err != nil {
		t.Fatalf("canonicalExistingAbsDirs() error = %v", err)
	}
	if len(got) != 1 || got[0] != root {
		t.Errorf("canonicalExistingAbsDirs() = %v, want [%s]", got, root)
	}
	if empty, err := canonicalExistingAbsDirs(nil, canonicalPathOptions{label: "dir"}); err != nil || len(empty) != 0 {
		t.Errorf("canonicalExistingAbsDirs(nil) = (%v, %v), want (nil, nil)", empty, err)
	}

	tests := []struct {
		name    string
		raw     []string
		opts    canonicalPathOptions
		wantErr string
	}{
		{name: "empty message", raw: []string{" "}, opts: canonicalPathOptions{label: "extra root", emptyMessage: "extra root path is empty"}, wantErr: "extra root path is empty"},
		{name: "relative", raw: []string{"rel"}, opts: canonicalPathOptions{prefix: "editor file io: ", label: "root"}, wantErr: "editor file io: root \"rel\" must be an absolute path"},
		{name: "missing", raw: []string{filepath.Join(base, "missing")}, opts: canonicalPathOptions{label: "cwd"}, wantErr: fmt.Sprintf("resolve cwd %q", filepath.Join(base, "missing"))},
		{name: "not a directory", raw: []string{file}, opts: canonicalPathOptions{label: "extra root"}, wantErr: "is not a directory"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := canonicalExistingAbsDirs(tt.raw, tt.opts)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("canonicalExistingAbsDirs() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
