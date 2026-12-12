package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestMXCPinMakefileSync keeps the launcher pins in the Makefile, mxc_pin.go,
// and the CI cache key from drifting apart. It parses files only: no make or
// network calls.
func TestMXCPinMakefileSync(t *testing.T) {
	makefile := readRepoFile(t, "Makefile")

	version := makefileAssignment(t, makefile, "MXC_VERSION")
	if version != mxcVersion {
		t.Errorf("Makefile MXC_VERSION = %q, mxcVersion = %q", version, mxcVersion)
	}

	url := strings.ReplaceAll(makefileAssignment(t, makefile, "MXC_ZIP_URL"), "$(MXC_VERSION)", version)
	wantURL := fmt.Sprintf("https://github.com/microsoft/mxc/releases/download/v%s/mxc-release-binaries.zip", version)
	if url != wantURL {
		t.Errorf("Makefile MXC_ZIP_URL = %q, want %q", url, wantURL)
	}

	if got := makefileAssignment(t, makefile, "MXC_EXE_SHA256"); got != mxcLauncherSHA256 {
		t.Errorf("Makefile MXC_EXE_SHA256 = %q, mxcLauncherSHA256 = %q", got, mxcLauncherSHA256)
	}

	zipSHA := makefileAssignment(t, makefile, "MXC_ZIP_SHA256")
	cacheKey := regexp.MustCompile(`(?m)^\s*key: mxc-release-binaries-([0-9a-f]{64})$`)

	workflow := readRepoFile(t, filepath.Join(".github", "workflows", "build-binaries.yml"))
	matches := cacheKey.FindAllStringSubmatch(workflow, -1)
	if len(matches) != 1 {
		t.Fatalf("found %d MXC cache keys in build-binaries.yml, want 1", len(matches))
	}
	if got := matches[0][1]; got != zipSHA {
		t.Errorf("build-binaries.yml MXC cache key digest = %q, Makefile MXC_ZIP_SHA256 = %q", got, zipSHA)
	}
}

// readRepoFile reads a path relative to the repository root from a package
// test working directory.
func readRepoFile(t *testing.T, rel string) string {
	t.Helper()

	path := filepath.Join("..", "..", rel)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// makefileAssignment returns the value of an anchored `NAME := value` line,
// requiring exactly one match so commented or duplicate pins cannot slip past.
func makefileAssignment(t *testing.T, makefile, name string) string {
	t.Helper()

	pattern := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + ` := ([^\s#]+)$`)
	matches := pattern.FindAllStringSubmatch(makefile, -1)
	if len(matches) != 1 {
		t.Fatalf("found %d %q assignments in Makefile, want 1", len(matches), name)
	}
	return matches[0][1]
}
