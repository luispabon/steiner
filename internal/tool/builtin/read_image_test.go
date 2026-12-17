package builtin

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestReadImageFile(t *testing.T) {
	// Create a temporary test PNG image.
	tmpFile, err := os.CreateTemp("", "test_image_*.png")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	defer func() {
		_ = os.Remove(tmpFile.Name())
	}()

	// Create a simple 2x2 PNG image.
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	img.Set(1, 0, color.RGBA{0, 255, 0, 255})
	img.Set(0, 1, color.RGBA{0, 0, 255, 255})
	img.Set(1, 1, color.RGBA{255, 255, 255, 255})

	if err := png.Encode(tmpFile, img); err != nil {
		t.Fatalf("Failed to encode PNG: %v", err)
	}
	if err := tmpFile.Close(); err != nil {
		t.Fatalf("Failed to close temp file: %v", err)
	}

	tests := []struct {
		name          string
		filePath      string
		displayPath   string
		wantErr       bool
		errContains   string
		wantImage     bool
		wantWidth     int
		wantHeight    int
		wantMediaType string
	}{
		{
			name:          "read valid PNG image",
			filePath:      tmpFile.Name(),
			displayPath:   "images/test.png",
			wantErr:       false,
			wantImage:     true,
			wantWidth:     2,
			wantHeight:    2,
			wantMediaType: "image/png",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := readImageFile(tt.filePath, tt.displayPath)
			if tt.wantErr {
				if err == nil {
					t.Errorf("readImageFile() error = nil, wantErr %v", tt.wantErr)
					return
				}
				if tt.errContains != "" && !containsString(err.Error(), tt.errContains) {
					t.Errorf("readImageFile() error = %q, expected to contain %q", err.Error(), tt.errContains)
				}
				return
			}
			if err != nil {
				t.Errorf("readImageFile() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if result == nil {
				t.Errorf("readImageFile() returned nil result")
				return
			}

			if !tt.wantImage && result.Image != nil {
				t.Errorf("readImageFile() Image = %+v, want nil", result.Image)
				return
			}

			if tt.wantImage {
				if result.Image == nil {
					t.Errorf("readImageFile() Image = nil, want non-nil")
					return
				}
				if result.Image.MediaType != tt.wantMediaType {
					t.Errorf("readImageFile() MediaType = %q, want %q", result.Image.MediaType, tt.wantMediaType)
				}
				if result.Image.Width != tt.wantWidth {
					t.Errorf("readImageFile() Width = %d, want %d", result.Image.Width, tt.wantWidth)
				}
				if result.Image.Height != tt.wantHeight {
					t.Errorf("readImageFile() Height = %d, want %d", result.Image.Height, tt.wantHeight)
				}
				if result.Image.Data == "" {
					t.Errorf("readImageFile() Data is empty, want base64-encoded content")
				}
				if result.Image.SizeBytes == 0 {
					t.Errorf("readImageFile() SizeBytes = 0, want > 0")
				}
				if result.Image.FilePath != tt.filePath {
					t.Errorf("readImageFile() FilePath = %q, want %q", result.Image.FilePath, tt.filePath)
				}
			}

			if result.Path != tt.displayPath {
				t.Errorf("readImageFile() Path = %q, want %q", result.Path, tt.displayPath)
			}

			if result.Output == "" {
				t.Errorf("readImageFile() Output is empty")
			}
		})
	}
}

func TestReadImageFileWebPDimensions(t *testing.T) {
	data, wantWidth, wantHeight := newTestWebP()
	path := t.TempDir() + "/image.webp"
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write WebP: %v", err)
	}

	result, err := readImageFile(path, "image.webp")
	if err != nil {
		t.Fatalf("readImageFile: %v", err)
	}
	if result.Image == nil {
		t.Fatal("readImageFile returned nil image")
	}
	if result.Image.Width != wantWidth || result.Image.Height != wantHeight {
		t.Errorf("dimensions = %dx%d, want %dx%d", result.Image.Width, result.Image.Height, wantWidth, wantHeight)
	}
	decoded, err := base64.StdEncoding.DecodeString(result.Image.Data)
	if err != nil {
		t.Fatalf("decode image data: %v", err)
	}
	if !bytes.Equal(decoded, data) {
		t.Error("readImageFile changed WebP bytes")
	}
}

func TestReadImageFileWebPMalformedHeaderFallback(t *testing.T) {
	// A malformed WebP header leaves webpDimensions at 0x0; dimensions are
	// advisory metadata, so the read still succeeds.
	data := []byte("RIFF\x00\x00\x00\x00WEBPjunk")
	path := filepath.Join(t.TempDir(), "image.webp")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write WebP: %v", err)
	}

	result, err := readImageFile(path, "image.webp")
	if err != nil {
		t.Fatalf("readImageFile: %v", err)
	}
	if result.Image == nil {
		t.Fatal("readImageFile returned nil image")
	}
	if result.Image.Width != 0 || result.Image.Height != 0 {
		t.Errorf("dimensions = %dx%d, want 0x0", result.Image.Width, result.Image.Height)
	}
	if result.Image.MediaType != "image/webp" {
		t.Errorf("media type = %q, want image/webp", result.Image.MediaType)
	}
}

func TestReadImageFileTooLarge(t *testing.T) {
	// Create a temporary file larger than 5MB.
	tmpFile, err := os.CreateTemp("", "large_image_*.bin")
	if err != nil {
		t.Fatalf("Failed to create temp file: %v", err)
	}
	defer func() {
		_ = os.Remove(tmpFile.Name())
	}()

	// Write 6MB of data.
	sizeBytes := 6 * 1024 * 1024
	if _, err := tmpFile.Write(make([]byte, sizeBytes)); err != nil {
		t.Fatalf("Failed to write to temp file: %v", err)
	}
	if err := tmpFile.Close(); err != nil {
		t.Fatalf("Failed to close temp file: %v", err)
	}

	result, err := readImageFile(tmpFile.Name(), "large_image.bin")
	if err == nil {
		t.Errorf("readImageFile() error = nil, want error for file > 5MB")
		return
	}
	if result != nil {
		t.Errorf("readImageFile() returned result with error: %v", err)
	}
	if !containsString(err.Error(), "too large") {
		t.Errorf("readImageFile() error = %q, expected to contain 'too large'", err.Error())
	}
}

func TestIsImageExtension(t *testing.T) {
	tests := []struct {
		ext  string
		want bool
	}{
		{".png", true},
		{".jpg", true},
		{".jpeg", true},
		{".gif", true},
		{".webp", true},
		{".PNG", true},
		{".go", false},
		{".txt", false},
		{".json", false},
	}

	for _, tt := range tests {
		t.Run(tt.ext, func(t *testing.T) {
			got := IsImageExtension(tt.ext)
			if got != tt.want {
				t.Errorf("IsImageExtension(%q) = %v, want %v", tt.ext, got, tt.want)
			}
		})
	}
}

func TestReadImageFileRejectsOversizedDimensions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bomb.png")
	if err := os.WriteFile(path, oversizedPNGHeader(t, 20000, 20000), 0o600); err != nil {
		t.Fatalf("write patched png: %v", err)
	}

	result, err := readImageFile(path, "bomb.png")
	if err == nil {
		t.Fatalf("readImageFile() error = nil, result = %#v, want pixel-limit error", result)
	}
	if !containsString(err.Error(), "exceed") {
		t.Errorf("readImageFile() error = %q, want pixel-limit message", err)
	}
	if result != nil {
		t.Errorf("readImageFile() result = %#v, want nil", result)
	}
}

// containsString is a helper to check if a string contains a substring.
func containsString(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// TestReadImageResultPathUsesForwardSlashesOnWindows pins D9 for image reads:
// ReadResult.Path is slash form while ImageBlock.FilePath stays native.
func TestReadImageResultPathUsesForwardSlashesOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("forward-slash result paths are Windows-specific; filepath.ToSlash is a no-op elsewhere")
	}
	path := filepath.Join(t.TempDir(), "pixel.png")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	if err := png.Encode(f, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatalf("encode image: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("close image: %v", err)
	}

	result, err := readImageFile(path, `images\pixel.png`)
	if err != nil {
		t.Fatalf("readImageFile: %v", err)
	}
	if result.Path != "images/pixel.png" {
		t.Errorf("Path = %q, want images/pixel.png", result.Path)
	}
	if result.Image == nil {
		t.Fatal("Image = nil, want image block")
	}
	if result.Image.FilePath != path {
		t.Errorf("Image.FilePath = %q, want native %q", result.Image.FilePath, path)
	}
}
