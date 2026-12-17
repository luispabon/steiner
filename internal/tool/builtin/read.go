package builtin

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"hash"
	"hash/crc32"
	"image"
	_ "image/gif"  // register GIF decoder for image.Decode
	_ "image/jpeg" // register JPEG decoder for image.Decode
	_ "image/png"  // register PNG decoder for image.Decode
	"os"
	"path/filepath"
	"strings"

	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/toolpreview"
)

// NewReadTool creates a ToolDef for the read tool.
func NewReadTool(env Env) tool.ToolDef {
	return tool.ToolDef{
		Name:            "read",
		ParallelSafe:    true,
		Description:     "Read a file or part of a file. Prefer offset and limit for large files. Use grep or glob first when locating code. Supports image files for visual inspection and returns image data plus dimensions/size metadata. Text line numbers are opt-in with `line_numbers`; output is bounded. Continue from `next_offset` when present. Exceptionally long individual lines may be truncated.",
		ParameterSchema: ReadSchema(),
		Handler: typedHandler(typedHandlerOptions[ReadInput]{
			name: "read",
			prepare: func(in *ReadInput) error {
				normalizeRead(in)
				return nil
			},
			run: func(ctx context.Context, in ReadInput) (any, error) {
				absPath, err := env.PathPolicy.ResolveReadPath(in.Path)
				if err != nil {
					return nil, fmt.Errorf("read: %w", err)
				}

				displayPath := readDisplayPath(env, absPath)

				// Handle images before applying text-file checks.
				if IsImageExtension(filepath.Ext(absPath)) {
					return readImageFile(absPath, displayPath)
				}

				fileHash, totalLines, lines, err := readTextFileContent(ctx, env, absPath, in.Offset, in.Limit)
				if err != nil {
					if len(lines) == 0 {
						return nil, fmt.Errorf("read: %w", err)
					}
					// Failed reads omit Path so the file tracker does not record them as observed.
					return &ReadResult{Output: strings.Join(lines, "")}, nil
				}
				if in.LineNumbers {
					for i := range lines {
						lines[i] = fmt.Sprintf("%6d│%s", in.Offset+i, lines[i])
					}
				}
				boundedOutput, startLine, endLine := boundReadOutput(lines, in.Offset)

				result := ReadResult{
					Path:       filepath.ToSlash(displayPath),
					FileHash:   fileHash,
					StartLine:  startLine,
					EndLine:    endLine,
					TotalLines: totalLines,
					Output:     boundedOutput,
				}

				if endLine > 0 && endLine < totalLines {
					result.NextOffset = endLine + 1
				}

				return result, nil
			},
		}),
	}
}

// readDisplayPath returns the display path for an absolute read path. Without a
// policy the path is shown relative to WorkDir. With a policy the policy's
// DisplayPath form is used: absolute, or /tmp-rooted for a sandbox tmp path. Only
// a policy form that is neither absolute nor /-rooted is relativized against
// WorkDir.
func readDisplayPath(env Env, absPath string) string {
	displayPath := relDisplayPath(env.WorkDir, absPath)
	if env.PathPolicy != nil {
		displayPath = env.PathPolicy.DisplayPath(absPath)
		// A Windows absolute path starts with a drive letter, so a
		// leading-slash test would relativize it against WorkDir.
		if !filepath.IsAbs(displayPath) && !strings.HasPrefix(displayPath, "/") {
			displayPath = relDisplayPath(env.WorkDir, displayPath)
		}
	}
	return displayPath
}

// boundReadOutput bounds lines and returns the rendered text plus the line
// range the page covers. Line endings dropped by bounding are restored,
// including CRLF.
func boundReadOutput(lines []string, offset int) (text string, startLine, endLine int) {
	boundedLines := boundLines(lines, lineBoundingConfig{maxLineRunes: readMaxLineRunes, maxOutputRunes: readMaxOutputRunes})
	for i := range boundedLines {
		if i < len(lines) && strings.HasSuffix(lines[i], "\n") && !strings.HasSuffix(boundedLines[i], "\n") {
			ending := "\n"
			if strings.HasSuffix(lines[i], "\r\n") {
				ending = "\r\n"
			}
			boundedLines[i] += ending
		}
	}
	text = strings.Join(boundedLines, "")
	startLine = offset
	endLine = startLine + len(boundedLines) - 1
	if len(boundedLines) == 0 {
		endLine = 0
	}
	return text, startLine, endLine
}

// readTextFileContent reads the requested text range, consulting the optional
// workspace reader for existing regular files. A reader error propagates
// without falling back to local disk.
func readTextFileContent(ctx context.Context, env Env, absPath string, offset, limit int) (string, int, []string, error) {
	if env.FileReader != nil {
		info, err := os.Stat(absPath)
		if err == nil && info.Mode().IsRegular() {
			hookPath, pathErr := workspaceReadPath(env, absPath)
			if pathErr != nil {
				return "", 0, nil, pathErr
			}
			content, handled, readErr := env.FileReader.ReadFile(ctx, hookPath)
			if readErr != nil {
				return "", 0, nil, readErr
			}
			if handled {
				return readOpenTextRange(bytes.NewReader(content), int64(len(content)), offset, limit)
			}
		}
	}
	return readTextRange(absPath, offset, limit)
}

// workspaceReadPath returns the path the workspace reader is asked for. A
// symlink resolves to its final target, renormalized through policy, so read
// and mutate address the same editor identity; a policy rejection of that
// target propagates instead of falling through. Any other path, and a link
// that cannot be resolved, keeps the path the caller named so disk behavior is
// unchanged.
func workspaceReadPath(env Env, absPath string) (string, error) {
	fi, err := os.Lstat(absPath)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return absPath, nil
	}
	target, err := filepath.EvalSymlinks(absPath)
	if err != nil {
		return absPath, nil
	}
	if env.PathPolicy == nil {
		return target, nil
	}
	resolved, resolveErr := env.PathPolicy.ResolveReadPath(target)
	if resolveErr != nil {
		return "", resolveErr
	}
	return resolved, nil
}

// readImageFile reads an image file, base64-encodes it, detects dimensions,
// and returns a ReadResult with an embedded ImageBlock.
func readImageFile(absPath, displayPath string) (*ReadResult, error) {
	info, err := os.Stat(absPath)
	if err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}
	if info.Size() > 5*1024*1024 {
		return nil, fmt.Errorf("read image: file too large (max 5MB, got %s)", toolpreview.FormatFileSize(int(info.Size())))
	}

	data, err := os.ReadFile(absPath)
	if err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}

	// Detect dimensions using stdlib image package, with the existing WebP
	// header parser as a fallback because stdlib has no WebP decoder.
	width, height := 0, 0
	if err := checkImagePixels(data); err != nil {
		return nil, fmt.Errorf("read image: %w", err)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err == nil {
		bounds := img.Bounds()
		width = bounds.Max.X
		height = bounds.Max.Y
	} else if strings.EqualFold(filepath.Ext(absPath), ".webp") {
		// Header parse errors leave dimensions at 0; they are advisory metadata.
		width, height, _ = webpDimensions(data)
	}
	// If decoding fails, we still proceed with width=0, height=0.

	// Detect media type from extension.
	ext := strings.ToLower(filepath.Ext(absPath))
	mediaType := ""
	switch ext {
	case ".png":
		mediaType = "image/png"
	case ".jpg", ".jpeg":
		mediaType = "image/jpeg"
	case ".gif":
		mediaType = "image/gif"
	case ".webp":
		mediaType = "image/webp"
	default:
		// Fallback (should not happen if IsImageExtension is correct).
		mediaType = "image/unknown"
	}

	// Base64 encode.
	encoded := base64.StdEncoding.EncodeToString(data)

	// Build summary string.
	var summary string
	if width > 0 {
		summary = fmt.Sprintf("[image: %dx%d %s %s]", width, height, ext[1:], toolpreview.FormatFileSize(len(data)))
	} else {
		summary = fmt.Sprintf("[image: %s %s]", ext[1:], toolpreview.FormatFileSize(len(data)))
	}

	return &ReadResult{
		Path:   filepath.ToSlash(displayPath),
		Output: summary,
		Image: &ImageBlock{
			FilePath:  absPath,
			MediaType: mediaType,
			Data:      encoded,
			Width:     width,
			Height:    height,
			SizeBytes: len(data),
		},
	}, nil
}

func hashAndCountLinesBytes(data []byte) (string, int) {
	w := &hashLineWriter{crc: crc32.NewIEEE()}
	_, _ = w.Write(data)
	return w.result()
}

func (w *hashLineWriter) result() (string, int) {
	lines := w.newlines
	if w.size > 0 && !w.endsNewline {
		lines++
	}
	return fmt.Sprintf("%08X", w.crc.Sum32()), lines
}

// hashLineWriter feeds a CRC32 with content whose per-line trailing
// whitespace (tab, space, CR) is trimmed, while counting newlines.
type hashLineWriter struct {
	crc         hash.Hash32
	pending     []byte
	newlines    int
	size        int64
	endsNewline bool
}

func (w *hashLineWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		w.size += int64(len(p))
		w.endsNewline = p[len(p)-1] == '\n'
	}
	start := 0
	for i, c := range p {
		if c == '\n' {
			w.newlines++
			w.emit(p[start:i])
			w.pending = w.pending[:0]
			_, _ = w.crc.Write([]byte{'\n'})
			start = i + 1
		}
	}
	w.emit(p[start:])
	return len(p), nil
}

// emit hashes seg (which contains no newline), holding back its trailing
// whitespace run until a later non-whitespace byte proves it is interior.
func (w *hashLineWriter) emit(seg []byte) {
	end := len(seg)
	for end > 0 && isTrimByte(seg[end-1]) {
		end--
	}
	if end == 0 {
		w.pending = append(w.pending, seg...)
		return
	}
	_, _ = w.crc.Write(w.pending)
	_, _ = w.crc.Write(seg[:end])
	w.pending = append(w.pending[:0], seg[end:]...)
}

func isTrimByte(c byte) bool { return c == '\t' || c == ' ' || c == '\r' }
