package tui

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestShortenAttachedImagePath(t *testing.T) {
	t.Parallel()
	// Fixture roots come from t.TempDir so they are absolute on every platform,
	// which keeps the workspace-relative branch in play on Windows. Expectations
	// use the native separators the renderer emits.
	testHomeDir := t.TempDir()
	workingDir := filepath.Join(testHomeDir, "project")
	homeDir := testHomeDir
	outsidePath := filepath.Join(t.TempDir(), "image.png")

	tests := []struct {
		name         string
		filePath     string
		workingDir   string
		homeDir      string
		maxWidth     int
		want         string // Exact expected value
		wantEllipsis bool   // Whether ellipsis is expected when maxWidth is enforced
	}{
		{
			name:         "workspace-relative path",
			filePath:     filepath.Join(workingDir, ".steiner", "tmp", "images", "test.png"),
			workingDir:   workingDir,
			homeDir:      homeDir,
			maxWidth:     100,
			want:         filepath.FromSlash(".steiner/tmp/images/test.png"),
			wantEllipsis: false,
		},
		{
			name:         "home-relative fallback",
			filePath:     filepath.Join(homeDir, "other", "place", "image.png"),
			workingDir:   "",
			homeDir:      homeDir,
			maxWidth:     100,
			want:         filepath.Join("~", "other", "place", "image.png"),
			wantEllipsis: false,
		},
		{
			name:         "absolute path with no shortening",
			filePath:     outsidePath,
			workingDir:   workingDir,
			homeDir:      homeDir,
			maxWidth:     100,
			want:         outsidePath,
			wantEllipsis: false,
		},
		{
			name:         "long path gets ellipsis",
			filePath:     filepath.Join(workingDir, ".steiner", "tmp", "images", "very_long_filename_that_exceeds_width.png"),
			workingDir:   workingDir,
			homeDir:      homeDir,
			maxWidth:     20,
			want:         "", // Don't check exact value, just ellipsis
			wantEllipsis: true,
		},
		{
			name:         "empty working dir falls back to home-relative",
			filePath:     filepath.Join(homeDir, "photos", "image.png"),
			workingDir:   "",
			homeDir:      homeDir,
			maxWidth:     100,
			want:         filepath.Join("~", "photos", "image.png"),
			wantEllipsis: false,
		},
		{
			name:         "relative working dir returns absolute path",
			filePath:     outsidePath,
			workingDir:   "relative/path",
			homeDir:      homeDir,
			maxWidth:     100,
			want:         outsidePath,
			wantEllipsis: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := shortenAttachedImagePath(tc.filePath, tc.workingDir, tc.homeDir, tc.maxWidth)
			if tc.wantEllipsis {
				if !strings.Contains(got, "…") {
					t.Errorf("shortenAttachedImagePath = %q, expected ellipsis for long path with maxWidth %d", got, tc.maxWidth)
				}
			} else {
				if got != tc.want {
					t.Errorf("shortenAttachedImagePath = %q, want %q", got, tc.want)
				}
			}
		})
	}
}

func TestShortenAttachedImagePathWithRelativeCheck(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	workingDir := filepath.Join(homeDir, "project")
	filePath := filepath.Join(workingDir, filepath.FromSlash(".steiner/tmp/images/test.png"))

	got := shortenAttachedImagePath(filePath, workingDir, homeDir, 100)
	want := filepath.FromSlash(".steiner/tmp/images/test.png")
	if got != want {
		t.Errorf("shortenAttachedImagePath = %q, want %q", got, want)
	}
}

func TestShortenAttachedImagePathEllipsis(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	workingDir := filepath.Join(homeDir, "project")
	// Create a long path that will be shortened
	filePath := filepath.Join(workingDir, filepath.FromSlash(".steiner/tmp/images/very_long_name_that_exceeds_limit.png"))

	got := shortenAttachedImagePath(filePath, workingDir, homeDir, 15)
	// Should contain middle-ellipsis
	if !strings.Contains(got, "…") {
		t.Errorf("shortenAttachedImagePath = %q, expected ellipsis for long path", got)
	}
}

func TestShortenAttachedImagePathHomeRelative(t *testing.T) {
	t.Parallel()
	homeDir := t.TempDir()
	filePath := filepath.Join(homeDir, "photos", "image.png")

	got := shortenAttachedImagePath(filePath, "", homeDir, 100)
	want := filepath.Join("~", "photos", "image.png")
	if got != want {
		t.Errorf("shortenAttachedImagePath = %q, want %q", got, want)
	}
}
