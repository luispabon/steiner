package tui

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// clipboardImageMsg is returned by the async clipboard read command.
type clipboardImageMsg struct {
	block agent.ImageBlock
	err   error // non-nil means paste failed (silently ignored for no-image case)
}

// pasteImageCmd returns a tea.Cmd that reads the clipboard asynchronously.
// Returns nil (no-op) when no image and no image file path found.
func pasteImageCmd(store *agent.ImageStore) tea.Cmd {
	return func() tea.Msg {
		// 1. Try clipboard image
		data, mimeType, err := ReadClipboardImage()
		if err == nil && len(data) > 0 {
			return buildClipboardImageMsg(data, mimeType, store)
		}

		// 2. Try clipboard text as file path
		text, err := ReadClipboardText()
		if err != nil || text == "" {
			return nil
		}
		text = strings.TrimSpace(text)
		if !builtin.IsImageExtension(filepath.Ext(text)) {
			return nil
		}
		fileData, err := readClipboardImageFile(text)
		if err != nil {
			return nil
		}
		// detect MIME from file content
		mimeType = http.DetectContentType(fileData)
		return buildClipboardImageMsg(fileData, mimeType, store)
	}
}

func readClipboardImageFile(path string) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		// Read result determines clipboard paste outcome; close errors are not actionable here.
		_ = file.Close()
	}()

	data, err := io.ReadAll(io.LimitReader(file, clipboardMaxImageBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > clipboardMaxImageBytes {
		return nil, ErrImageTooLarge
	}
	return data, nil
}

func buildClipboardImageMsg(data []byte, mimeType string, store *agent.ImageStore) tea.Msg {
	resized, w, h, err := builtin.ResizeImageIfNeeded(data)
	if err != nil {
		return clipboardImageMsg{err: err}
	}
	storedMIME := http.DetectContentType(resized)
	if storedMIME == "application/octet-stream" {
		storedMIME = mimeType
	}
	encoded := base64.StdEncoding.EncodeToString(resized)
	block := agent.ImageBlock{
		MediaType: storedMIME,
		Data:      encoded,
		Width:     w,
		Height:    h,
		SizeBytes: len(resized),
	}

	if store != nil {
		id, err := randomHex(4)
		if err != nil {
			return clipboardImageMsg{err: err}
		}
		ext := extFromMIME(storedMIME)
		filename := fmt.Sprintf("%s_%s.%s", time.Now().Format("20060102_150405"), id, ext)
		path := filepath.Join(store.Dir(), filename)
		// Disk persistence is best-effort: the image works in-session via base64
		// data even when disk writes fail. The image is still registered so it
		// has an ID; recall then fails cleanly when the file is missing.
		if mkErr := os.MkdirAll(store.Dir(), 0o755); mkErr != nil {
			path = ""
		} else if writeErr := os.WriteFile(path, resized, 0o644); writeErr != nil {
			path = ""
		}
		ref := store.Register(path, storedMIME, w, h, len(resized))
		block.ID = ref.ID
		block.FilePath = ref.FilePath
	}

	return clipboardImageMsg{block: block}
}

// randomRead is a test seam; production code uses crypto/rand.Read.
var randomRead = rand.Read

// randomHex returns n random bytes hex-encoded (2n characters).
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := randomRead(b); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// extFromMIME maps common image MIME types to file extensions.
func extFromMIME(mimeType string) string {
	switch mimeType {
	case "image/jpeg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	default:
		return "png"
	}
}
