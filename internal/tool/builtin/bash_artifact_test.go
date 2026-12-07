//go:build unix || windows

package builtin

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
)

var bashArtifactNameRE = regexp.MustCompile(`^\.steiner/tmp/bash-output/[0-9a-f]{32}\.log$`)

func TestBashArtifactSizeLimit(t *testing.T) {
	dir := t.TempDir()
	if _, err := saveBashArtifact(dir, make([]byte, bashArtifactMaxBytes)); err != nil {
		t.Fatalf("body at limit rejected: %v", err)
	}
	_, err := saveBashArtifact(dir, make([]byte, bashArtifactMaxBytes+1))
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("err = %v, want too large", err)
	}
}

func TestBashArtifactConcurrentUnique(t *testing.T) {
	dir := t.TempDir()
	const n = 32
	paths := make([]string, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			paths[i], errs[i] = saveBashArtifact(dir, []byte{byte(i)})
		}()
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("save %d: %v", i, errs[i])
		}
		if seen[paths[i]] {
			t.Fatalf("duplicate path %q", paths[i])
		}
		seen[paths[i]] = true
		got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(paths[i])))
		if err != nil || len(got) != 1 || got[0] != byte(i) {
			t.Fatalf("path %q content = %v, %v", paths[i], got, err)
		}
	}
}

func TestBashArtifactMissingWorkDir(t *testing.T) {
	if _, err := saveBashArtifact(filepath.Join(t.TempDir(), "missing"), []byte("x")); err == nil {
		t.Fatal("expected error for missing workDir")
	}
}
