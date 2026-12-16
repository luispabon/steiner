package acp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
)

func TestConvertPromptContentTextAndImagesOrder(t *testing.T) {
	encoded, raw := pngPromptImage(t, 4, 3)
	blocks := []sdk.ContentBlock{
		promptTextBlock("first"),
		promptImageBlock("image/png", encoded),
		promptTextBlock("second"),
		promptTextResourceBlock(`file:///tmp/a&b".txt`, "body <raw>"),
		promptResourceLinkBlock("https://example.com/a?x=1&y=2"),
		promptBlobResourceBlock("file:///tmp/pic.png", promptStringPtr("image/png"), encoded),
	}

	gotText, gotImages, err := convertPromptContent(blocks)
	if err != nil {
		t.Fatalf("convertPromptContent() error = %v", err)
	}
	wantText := "first\n\nsecond\n\n<file uri=\"file:///tmp/a&amp;b&quot;.txt\">body <raw></file>\n\nReferenced file: https://example.com/a?[redacted]"
	if gotText != wantText {
		t.Errorf("convertPromptContent() text = %q, want %q", gotText, wantText)
	}
	wantImage := agent.ImageBlock{
		MediaType: "image/png",
		Data:      encoded,
		Width:     4,
		Height:    3,
		SizeBytes: len(raw),
	}
	wantImages := []agent.ImageBlock{wantImage, wantImage}
	if !reflect.DeepEqual(gotImages, wantImages) {
		t.Errorf("convertPromptContent() images = %+v, want %+v", gotImages, wantImages)
	}
}

func TestConvertPromptContentEmptyAndEmptyText(t *testing.T) {
	tests := []struct {
		name   string
		blocks []sdk.ContentBlock
		want   string
	}{
		{name: "nil"},
		{name: "empty text", blocks: []sdk.ContentBlock{promptTextBlock("")}},
		{name: "empty text between text", blocks: []sdk.ContentBlock{
			promptTextBlock("a"),
			promptTextBlock(""),
			promptTextBlock("b"),
		}, want: "a\n\nb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, images, err := convertPromptContent(tt.blocks)
			if err != nil {
				t.Fatalf("convertPromptContent() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("convertPromptContent() text = %q, want %q", got, tt.want)
			}
			if len(images) != 0 {
				t.Errorf("convertPromptContent() images = %+v, want none", images)
			}
		})
	}
}

func TestConvertPromptContentImageFormats(t *testing.T) {
	pngEncoded, pngRaw := pngPromptImage(t, 2, 2)
	jpegEncoded, jpegRaw := jpegPromptImage(t, 2, 2)
	gifEncoded, gifRaw := gifPromptImage(t, 2, 2)
	webpEncoded, webpRaw := webpPromptImage(3, 2)

	tests := []struct {
		name      string
		mediaType string
		encoded   string
		wantType  string
		wantW     int
		wantH     int
		wantSize  int
	}{
		{name: "png", mediaType: "image/png", encoded: pngEncoded, wantType: "image/png", wantW: 2, wantH: 2, wantSize: len(pngRaw)},
		{name: "jpeg", mediaType: "image/jpeg", encoded: jpegEncoded, wantType: "image/jpeg", wantW: 2, wantH: 2, wantSize: len(jpegRaw)},
		{name: "jpg alias", mediaType: " IMAGE/JPG ", encoded: jpegEncoded, wantType: "image/jpeg", wantW: 2, wantH: 2, wantSize: len(jpegRaw)},
		{name: "gif", mediaType: "image/gif", encoded: gifEncoded, wantType: "image/gif", wantW: 2, wantH: 2, wantSize: len(gifRaw)},
		{name: "webp", mediaType: "image/webp", encoded: webpEncoded, wantType: "image/webp", wantW: 3, wantH: 2, wantSize: len(webpRaw)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, images, err := convertPromptContent([]sdk.ContentBlock{promptImageBlock(tt.mediaType, tt.encoded)})
			if err != nil {
				t.Fatalf("convertPromptContent() error = %v", err)
			}
			want := agent.ImageBlock{
				MediaType: tt.wantType,
				Data:      tt.encoded,
				Width:     tt.wantW,
				Height:    tt.wantH,
				SizeBytes: tt.wantSize,
			}
			if len(images) != 1 || !reflect.DeepEqual(images[0], want) {
				t.Errorf("convertPromptContent() images = %+v, want [%+v]", images, want)
			}
		})
	}
}

func TestConvertPromptContentResizesLargeImage(t *testing.T) {
	encoded, raw := pngPromptImage(t, 2100, 2)
	_, images, err := convertPromptContent([]sdk.ContentBlock{promptImageBlock("image/png", encoded)})
	if err != nil {
		t.Fatalf("convertPromptContent() error = %v", err)
	}
	if len(images) != 1 {
		t.Fatalf("convertPromptContent() images = %d, want 1", len(images))
	}
	got := images[0]
	if got.MediaType != "image/png" || got.Width != 2048 || got.Height != 1 {
		t.Errorf("convertPromptContent() image = %+v, want image/png 2048x1", got)
	}
	if got.Data == encoded {
		t.Error("convertPromptContent() kept oversized image data unchanged")
	}
	resized, err := base64.StdEncoding.DecodeString(got.Data)
	if err != nil {
		t.Fatalf("decode resized image data: %v", err)
	}
	if len(resized) != got.SizeBytes || got.SizeBytes == len(raw) {
		t.Errorf("convertPromptContent() SizeBytes = %d, resized bytes = %d, original = %d", got.SizeBytes, len(resized), len(raw))
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(resized))
	if err != nil {
		t.Fatalf("decode resized image config: %v", err)
	}
	if cfg.Width != 2048 || cfg.Height != 1 {
		t.Errorf("resized image dimensions = %dx%d, want 2048x1", cfg.Width, cfg.Height)
	}
}

func TestConvertPromptContentRejectsLargeWebP(t *testing.T) {
	encoded, _ := webpPromptImage(2049, 2)
	_, _, err := convertPromptContent([]sdk.ContentBlock{promptImageBlock("image/webp", encoded)})
	if err == nil || !strings.Contains(err.Error(), "cannot be resized") {
		t.Fatalf("convertPromptContent() error = %v, want resize error", err)
	}
}

func TestConvertPromptContentResourceLinkTargets(t *testing.T) {
	tests := []struct {
		name        string
		uri         string
		wantPosix   string
		wantWindows string
	}{
		{
			name:        "unix file uri",
			uri:         "file:///home/user/notes.txt",
			wantPosix:   "/home/user/notes.txt",
			wantWindows: `\home\user\notes.txt`,
		},
		{
			name:        "percent decoded",
			uri:         "file:///home/user/my%20notes.txt",
			wantPosix:   "/home/user/my notes.txt",
			wantWindows: `\home\user\my notes.txt`,
		},
		{
			name:        "windows drive uri",
			uri:         "file:///C:/Users/Alice/My%20Project/main.go",
			wantPosix:   "C:/Users/Alice/My Project/main.go",
			wantWindows: `C:\Users\Alice\My Project\main.go`,
		},
		{
			name:        "windows opaque uri",
			uri:         "file:C:/Users/Bob/a%20b.txt",
			wantPosix:   "C:/Users/Bob/a b.txt",
			wantWindows: `C:\Users\Bob\a b.txt`,
		},
		{
			name:        "localhost authority",
			uri:         "file://localhost/home/me/x.txt",
			wantPosix:   "/home/me/x.txt",
			wantWindows: `\home\me\x.txt`,
		},
		{
			name:        "unc path",
			uri:         "file://server/share/x%20y.txt",
			wantPosix:   "//server/share/x y.txt",
			wantWindows: `\\server\share\x y.txt`,
		},
		{
			name:        "https query redacted",
			uri:         "https://example.com/a%20b?x=1",
			wantPosix:   "https://example.com/a%20b?[redacted]",
			wantWindows: "https://example.com/a%20b?[redacted]",
		},
		{
			name:        "custom scheme query redacted",
			uri:         "custom://resource?id=1",
			wantPosix:   "custom://resource?[redacted]",
			wantWindows: "custom://resource?[redacted]",
		},
		{
			name:        "https credentials redacted",
			uri:         "https://user:token@host/x?token=abc",
			wantPosix:   "https://[redacted]@host/x?[redacted]",
			wantWindows: "https://[redacted]@host/x?[redacted]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, images, err := convertPromptContent([]sdk.ContentBlock{promptResourceLinkBlock(tt.uri)})
			if err != nil {
				t.Fatalf("convertPromptContent() error = %v", err)
			}
			if len(images) != 0 {
				t.Errorf("convertPromptContent() images = %+v, want none", images)
			}
			want := tt.wantPosix
			if runtime.GOOS == "windows" {
				want = tt.wantWindows
			}
			if got != "Referenced file: "+want {
				t.Errorf("convertPromptContent() text = %q, want %q", got, "Referenced file: "+want)
			}
		})
	}
}

func TestConvertPromptContentRejectsInvalidBlocks(t *testing.T) {
	validText := &sdk.ContentBlockText{Type: "text", Text: "x"}
	invalidImage := base64.StdEncoding.EncodeToString([]byte("not an image"))
	tests := []struct {
		name    string
		blocks  []sdk.ContentBlock
		wantErr string
	}{
		{
			name:    "empty block",
			blocks:  []sdk.ContentBlock{{}},
			wantErr: "empty content block",
		},
		{
			name: "multiple variants",
			blocks: []sdk.ContentBlock{{
				Text:  validText,
				Audio: &sdk.ContentBlockAudio{Type: "audio", MimeType: "audio/wav", Data: "AAAA"},
			}},
			wantErr: "multiple content variants",
		},
		{
			name: "audio",
			blocks: []sdk.ContentBlock{{Audio: &sdk.ContentBlockAudio{
				Type: "audio", MimeType: "audio/wav", Data: "AAAA",
			}}},
			wantErr: "audio content is not supported",
		},
		{
			name:    "unsupported image type",
			blocks:  []sdk.ContentBlock{promptImageBlock("image/svg+xml", encodedBytes([]byte("<svg/>")))},
			wantErr: "unsupported image media type",
		},
		{
			name:    "empty image data",
			blocks:  []sdk.ContentBlock{promptImageBlock("image/png", "  ")},
			wantErr: "image data is empty",
		},
		{
			name:    "invalid base64",
			blocks:  []sdk.ContentBlock{promptImageBlock("image/png", "%%%")},
			wantErr: "not valid base64",
		},
		{
			name:    "invalid image bytes",
			blocks:  []sdk.ContentBlock{promptImageBlock("image/png", invalidImage)},
			wantErr: "decode image",
		},
		{
			name:    "invalid webp header",
			blocks:  []sdk.ContentBlock{promptImageBlock("image/webp", invalidImage)},
			wantErr: "decode image",
		},
		{
			name: "blob missing mime",
			blocks: []sdk.ContentBlock{promptBlobResourceBlock(
				"file:///tmp/a.bin", nil, encodedBytes([]byte("data")),
			)},
			wantErr: "mime type is required",
		},
		{
			name: "unsupported blob",
			blocks: []sdk.ContentBlock{promptBlobResourceBlock(
				"file:///tmp/a.pdf", promptStringPtr("application/pdf"), encodedBytes([]byte("data")),
			)},
			wantErr: "unsupported image media type",
		},
		{
			name: "invalid blob image",
			blocks: []sdk.ContentBlock{promptBlobResourceBlock(
				"file:///tmp/a.png", promptStringPtr("image/png"), invalidImage,
			)},
			wantErr: "decode image",
		},
		{
			name: "empty embedded resource",
			blocks: []sdk.ContentBlock{{Resource: &sdk.ContentBlockResource{
				Type: "resource",
			}}},
			wantErr: "embedded resource is empty",
		},
		{
			name: "embedded resource with both contents",
			blocks: []sdk.ContentBlock{{Resource: &sdk.ContentBlockResource{
				Type: "resource",
				Resource: sdk.EmbeddedResourceResource{
					TextResourceContents: &sdk.TextResourceContents{Uri: "file:///tmp/a.txt", Text: "x"},
					BlobResourceContents: &sdk.BlobResourceContents{Uri: "file:///tmp/a.txt", Blob: "AAAA"},
				},
			}}},
			wantErr: "multiple contents",
		},
		{
			name:    "text resource empty uri",
			blocks:  []sdk.ContentBlock{promptTextResourceBlock(" ", "x")},
			wantErr: "embedded text resource uri is empty",
		},
		{
			name:    "resource link empty uri",
			blocks:  []sdk.ContentBlock{promptResourceLinkBlock(" ")},
			wantErr: "resource link uri is empty",
		},
		{
			name:    "resource link invalid uri",
			blocks:  []sdk.ContentBlock{promptResourceLinkBlock("file:///tmp/%zz")},
			wantErr: "invalid resource link uri",
		},
		{
			name:    "file uri without path",
			blocks:  []sdk.ContentBlock{promptResourceLinkBlock("file://")},
			wantErr: "file uri has no path",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, images, err := convertPromptContent(tt.blocks)
			if err == nil {
				t.Fatalf("convertPromptContent() = (%q, %+v, nil), want error containing %q", text, images, tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("convertPromptContent() error = %q, want substring %q", err.Error(), tt.wantErr)
			}
			if text != "" || images != nil {
				t.Errorf("convertPromptContent() returned partial (%q, %+v) on error", text, images)
			}
		})
	}
}

func TestConvertPromptContentRejectsOversizedImage(t *testing.T) {
	overLimit := strings.Repeat("A", base64.StdEncoding.EncodedLen(maxPromptImageBytes)+4)
	_, _, err := convertPromptContent([]sdk.ContentBlock{promptImageBlock("image/png", overLimit)})
	if err == nil || !strings.Contains(err.Error(), "exceeds 5 MB limit") {
		t.Fatalf("convertPromptContent() error = %v, want size limit error", err)
	}
}

func TestConvertPromptContentDoesNotAccessReferencedFiles(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.txt")
	rawURI := "file:///" + strings.TrimPrefix(filepath.ToSlash(missing), "/")
	blocks := []sdk.ContentBlock{
		promptTextResourceBlock(rawURI, "embedded"),
		promptResourceLinkBlock(rawURI),
	}
	gotText, _, err := convertPromptContent(blocks)
	if err != nil {
		t.Fatalf("convertPromptContent() error = %v", err)
	}
	wantText := "<file uri=\"" + rawURI + "\">embedded</file>\n\nReferenced file: " + missing
	if gotText != wantText {
		t.Errorf("convertPromptContent() text = %q, want %q", gotText, wantText)
	}
	if _, statErr := os.Stat(missing); !os.IsNotExist(statErr) {
		t.Fatalf("referenced test path exists or stat failed unexpectedly: %v", statErr)
	}
}

func promptTextBlock(text string) sdk.ContentBlock {
	return sdk.ContentBlock{Text: &sdk.ContentBlockText{Type: "text", Text: text}}
}

func promptImageBlock(mimeType, data string) sdk.ContentBlock {
	return sdk.ContentBlock{Image: &sdk.ContentBlockImage{Type: "image", MimeType: mimeType, Data: data}}
}

func promptTextResourceBlock(uri, text string) sdk.ContentBlock {
	return sdk.ContentBlock{Resource: &sdk.ContentBlockResource{
		Type: "resource",
		Resource: sdk.EmbeddedResourceResource{
			TextResourceContents: &sdk.TextResourceContents{Uri: uri, Text: text},
		},
	}}
}

func promptBlobResourceBlock(uri string, mimeType *string, blob string) sdk.ContentBlock {
	return sdk.ContentBlock{Resource: &sdk.ContentBlockResource{
		Type: "resource",
		Resource: sdk.EmbeddedResourceResource{
			BlobResourceContents: &sdk.BlobResourceContents{Uri: uri, MimeType: mimeType, Blob: blob},
		},
	}}
}

func promptResourceLinkBlock(uri string) sdk.ContentBlock {
	return sdk.ContentBlock{ResourceLink: &sdk.ContentBlockResourceLink{Type: "resource_link", Name: "file", Uri: uri}}
}

func promptStringPtr(value string) *string { return &value }

func encodedBytes(data []byte) string { return base64.StdEncoding.EncodeToString(data) }

func pngPromptImage(t *testing.T, width, height int) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), buf.Bytes()
}

func jpegPromptImage(t *testing.T, width, height int) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), buf.Bytes()
}

func gifPromptImage(t *testing.T, width, height int) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := gif.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height)), nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), buf.Bytes()
}

func webpPromptImage(width, height int) (string, []byte) {
	raw := make([]byte, 30)
	copy(raw[0:4], "RIFF")
	binary.LittleEndian.PutUint32(raw[4:8], uint32(len(raw)-8))
	copy(raw[8:12], "WEBP")
	copy(raw[12:16], "VP8X")
	w := width - 1
	h := height - 1
	raw[24] = byte(w)
	raw[25] = byte(w >> 8)
	raw[26] = byte(w >> 16)
	raw[27] = byte(h)
	raw[28] = byte(h >> 8)
	raw[29] = byte(h >> 16)
	return base64.StdEncoding.EncodeToString(raw), raw
}
