package builtin

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// saveFetchedContent writes content to a content-addressed file under
// .steiner/tmp/fetched/ within workDir and returns a FetchURLResult
// describing the saved file plus a bounded preview. URL and StatusCode are
// left zero-value for the caller to set.
func saveFetchedContent(workDir, content, contentType string, truncated bool, maxSize int) (*FetchURLResult, error) {
	ext := extensionFromContentType(contentType)
	relPath, _, err := saveFetchedBytes(workDir, []byte(content), ext, 0o644)
	if err != nil {
		return nil, fmt.Errorf("save fetched content: %w", err)
	}

	runes := []rune(content)
	previewRunes := runes
	if len(runes) > savedContentPreviewRunes {
		previewRunes = runes[:savedContentPreviewRunes]
	}
	preview := string(previewRunes)

	nextOffset := strings.Count(preview, "\n") + 1
	totalLines := strings.Count(content, "\n") + 1

	message := fmt.Sprintf(
		"Saved %d bytes (%d lines). Use the read tool with offset and limit to page through it.",
		len(content), totalLines,
	)
	if truncated {
		message = truncatedSaveMessage(len(content), maxSize)
	}

	return &FetchURLResult{
		Content:       preview,
		ContentLength: len(runes),
		FilePath:      relPath,
		NextOffset:    nextOffset,
		Message:       message,
		TotalLines:    totalLines,
	}, nil
}

// saveFetchedImage writes raw image bytes to a content-addressed file under
// .steiner/tmp/fetched/ within workDir. Image files are kept out of the tool
// result so the caller can request them with the read tool.
func saveFetchedImage(workDir string, image *fetchedImage) (*FetchURLResult, error) {
	relPath, _, err := saveFetchedBytes(workDir, image.data, image.extension, 0o600)
	if err != nil {
		return nil, fmt.Errorf("save fetched image: %w", err)
	}

	return &FetchURLResult{
		ContentLength: len(image.data),
		FilePath:      relPath,
		Message:       "Image saved. Call the read tool with this path to inspect it.",
	}, nil
}

// saveFetchedBytes writes data to a content-addressed file under
// .steiner/tmp/fetched/ within workDir and returns its relative and absolute
// paths.
func saveFetchedBytes(workDir string, data []byte, extension string, mode os.FileMode) (relPath, absPath string, err error) { //nolint:unparam // callers only consume relPath; absPath stays on the shared save helper.
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	relPath = filepath.Join(toolArtifactSteinerDir, toolArtifactTmpDir, fetchedArtifactDir, hash[:12]+extension)
	absPath = filepath.Join(workDir, relPath)

	if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
		return "", "", err
	}
	if err := writeFileAtomic(absPath, data, mode); err != nil {
		return "", "", err
	}
	return relPath, absPath, nil
}
