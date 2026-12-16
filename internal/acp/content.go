package acp

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

const (
	maxPromptImageBytes     = 5 * 1024 * 1024
	maxPromptImageDimension = 2048
)

var fileURIAttributeEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	"\"", "&quot;",
	"'", "&#39;",
)

// convertPromptContent converts ACP prompt content blocks into the plain text
// and image attachments core accepts for a user prompt. Conversion is pure: it
// never reads referenced paths, runs commands, or evaluates content.
func convertPromptContent(blocks []sdk.ContentBlock) (string, []agent.ImageBlock, error) {
	return convertPromptContentAt(blocks, 0)
}

func convertPromptContentAt(blocks []sdk.ContentBlock, offset int) (string, []agent.ImageBlock, error) {
	var (
		textParts []string
		images    []agent.ImageBlock
	)
	for i := range blocks {
		text, image, err := convertPromptBlock(blocks[i])
		if err != nil {
			return "", nil, fmt.Errorf("prompt content block %d: %w", i+offset, err)
		}
		if text != "" {
			textParts = append(textParts, text)
		}
		if image != nil {
			images = append(images, *image)
		}
	}
	return strings.Join(textParts, "\n\n"), images, nil
}

func convertPromptBlock(block sdk.ContentBlock) (string, *agent.ImageBlock, error) {
	variants := 0
	for _, present := range []bool{
		block.Text != nil,
		block.Image != nil,
		block.Audio != nil,
		block.ResourceLink != nil,
		block.Resource != nil,
	} {
		if present {
			variants++
		}
	}
	switch {
	case variants == 0:
		return "", nil, errors.New("empty content block")
	case variants > 1:
		return "", nil, errors.New("multiple content variants in one block")
	case block.Text != nil:
		return block.Text.Text, nil, nil
	case block.Image != nil:
		image, err := convertPromptImage(block.Image.MimeType, block.Image.Data)
		if err != nil {
			return "", nil, err
		}
		return "", &image, nil
	case block.Audio != nil:
		return "", nil, errors.New("audio content is not supported")
	case block.ResourceLink != nil:
		target, err := resourceLinkTarget(block.ResourceLink.Uri)
		if err != nil {
			return "", nil, err
		}
		return "Referenced file: " + target, nil, nil
	case block.Resource != nil:
		return convertEmbeddedResource(block.Resource.Resource)
	default:
		return "", nil, errors.New("empty content block")
	}
}

func convertEmbeddedResource(resource sdk.EmbeddedResourceResource) (string, *agent.ImageBlock, error) {
	switch {
	case resource.TextResourceContents != nil && resource.BlobResourceContents != nil:
		return "", nil, errors.New("embedded resource has multiple contents")
	case resource.TextResourceContents != nil:
		text := resource.TextResourceContents
		if strings.TrimSpace(text.Uri) == "" {
			return "", nil, errors.New("embedded text resource uri is empty")
		}
		uri := fileURIAttributeEscaper.Replace(text.Uri)
		return "<file uri=\"" + uri + "\">" + text.Text + "</file>", nil, nil
	case resource.BlobResourceContents != nil:
		blob := resource.BlobResourceContents
		if blob.MimeType == nil || strings.TrimSpace(*blob.MimeType) == "" {
			return "", nil, errors.New("embedded blob mime type is required")
		}
		image, err := convertPromptImage(*blob.MimeType, blob.Blob)
		if err != nil {
			return "", nil, fmt.Errorf("embedded blob: %w", err)
		}
		return "", &image, nil
	default:
		return "", nil, errors.New("embedded resource is empty")
	}
}

func resourceLinkTarget(rawURI string) (string, error) {
	if strings.TrimSpace(rawURI) == "" {
		return "", errors.New("resource link uri is empty")
	}
	parsed, err := url.Parse(rawURI)
	if err != nil {
		// Never echo rawURI: it may carry credentials or tokens.
		return "", errors.New("invalid resource link uri")
	}
	if !strings.EqualFold(parsed.Scheme, "file") {
		return redactCredentials(rawURI), nil
	}
	path, err := fileURIPath(parsed)
	if err != nil {
		return "", err
	}
	return path, nil
}

func fileURIPath(parsed *url.URL) (string, error) {
	path := parsed.Path
	if path == "" && parsed.Opaque != "" {
		decoded, err := url.PathUnescape(parsed.Opaque)
		if err != nil {
			return "", errors.New("invalid file uri path")
		}
		path = decoded
	}
	if parsed.Host != "" && !strings.EqualFold(parsed.Host, "localhost") {
		path = "//" + parsed.Host + path
	}
	if path == "" {
		return "", errors.New("file uri has no path")
	}
	if len(path) >= 3 && path[0] == '/' && isASCIIAlpha(path[1]) && path[2] == ':' {
		path = path[1:]
	}
	if runtime.GOOS == "windows" {
		path = filepath.FromSlash(path)
	}
	return path, nil
}

func isASCIIAlpha(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z'
}

func convertPromptImage(rawMediaType, encoded string) (agent.ImageBlock, error) {
	mediaType, err := normalizePromptImageMediaType(rawMediaType)
	if err != nil {
		return agent.ImageBlock{}, err
	}
	encoded = strings.TrimSpace(encoded)
	if encoded == "" {
		return agent.ImageBlock{}, errors.New("image data is empty")
	}
	if base64.StdEncoding.DecodedLen(len(encoded)) > maxPromptImageBytes+2 {
		return agent.ImageBlock{}, errors.New("image exceeds 5 MB limit")
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return agent.ImageBlock{}, errors.New("image data is not valid base64")
	}
	if len(decoded) == 0 {
		return agent.ImageBlock{}, errors.New("image data is empty")
	}
	if len(decoded) > maxPromptImageBytes {
		return agent.ImageBlock{}, errors.New("image exceeds 5 MB limit")
	}

	var (
		data          []byte
		width, height int
	)
	if mediaType == "image/webp" {
		width, height, err = webpDimensions(decoded)
		if err != nil {
			return agent.ImageBlock{}, fmt.Errorf("decode image: %w", err)
		}
		if width > maxPromptImageDimension || height > maxPromptImageDimension {
			return agent.ImageBlock{}, errors.New("webp image exceeds 2048 px and cannot be resized")
		}
		data = decoded
	} else {
		resized, w, h, err := builtin.ResizeImageIfNeeded(decoded)
		if err != nil {
			return agent.ImageBlock{}, fmt.Errorf("decode image: %w", err)
		}
		width, height = w, h
		if !bytes.Equal(resized, decoded) {
			data = resized
			mediaType = "image/png"
		} else {
			data = decoded
		}
	}

	return agent.ImageBlock{
		MediaType: mediaType,
		Data:      base64.StdEncoding.EncodeToString(data),
		Width:     width,
		Height:    height,
		SizeBytes: len(data),
	}, nil
}

func normalizePromptImageMediaType(raw string) (string, error) {
	mediaType := strings.ToLower(strings.TrimSpace(raw))
	if idx := strings.IndexByte(mediaType, ';'); idx >= 0 {
		mediaType = strings.TrimSpace(mediaType[:idx])
	}
	switch mediaType {
	case "image/png":
		return "image/png", nil
	case "image/jpeg", "image/jpg":
		return "image/jpeg", nil
	case "image/gif":
		return "image/gif", nil
	case "image/webp":
		return "image/webp", nil
	default:
		return "", fmt.Errorf("unsupported image media type %q", mediaType)
	}
}

func webpDimensions(data []byte) (int, int, error) {
	if len(data) < 16 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return 0, 0, errors.New("invalid webp header")
	}
	switch string(data[12:16]) {
	case "VP8X":
		if len(data) < 30 {
			return 0, 0, errors.New("invalid webp header")
		}
		width := 1 + int(data[24]) + int(data[25])<<8 + int(data[26])<<16
		height := 1 + int(data[27]) + int(data[28])<<8 + int(data[29])<<16
		return width, height, nil
	case "VP8 ":
		if len(data) < 30 || data[23] != 0x9d || data[24] != 0x01 || data[25] != 0x2a {
			return 0, 0, errors.New("invalid webp header")
		}
		width := int(binary.LittleEndian.Uint16(data[26:28])) & 0x3fff
		height := int(binary.LittleEndian.Uint16(data[28:30])) & 0x3fff
		return width, height, nil
	case "VP8L":
		if len(data) < 25 || data[20] != 0x2f {
			return 0, 0, errors.New("invalid webp header")
		}
		bits := binary.LittleEndian.Uint32(data[21:25])
		return 1 + int(bits&0x3fff), 1 + int((bits>>14)&0x3fff), nil
	default:
		return 0, 0, errors.New("unsupported webp chunk")
	}
}
