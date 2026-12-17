package tui

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
)

func stubRandomRead(t *testing.T, fn func([]byte) (int, error)) {
	t.Helper()
	old := randomRead
	randomRead = fn
	t.Cleanup(func() { randomRead = old })
}

func TestRandomHexReturnsEncodedBytes(t *testing.T) {
	stubRandomRead(t, func(b []byte) (int, error) {
		for i := range b {
			b[i] = byte(i + 1)
		}
		return len(b), nil
	})

	got, err := randomHex(4)
	if err != nil {
		t.Fatalf("randomHex(4) error = %v, want nil", err)
	}
	if got != "01020304" {
		t.Errorf("randomHex(4) = %q, want %q", got, "01020304")
	}
}

func TestRandomHexReturnsReadError(t *testing.T) {
	sentinel := errors.New("entropy unavailable")
	stubRandomRead(t, func([]byte) (int, error) { return 0, sentinel })

	got, err := randomHex(4)
	if !errors.Is(err, sentinel) {
		t.Fatalf("randomHex(4) error = %v, want wrapping %v", err, sentinel)
	}
	if got != "" {
		t.Errorf("randomHex(4) = %q, want empty on error", got)
	}
}

func TestBuildClipboardImageMsgSurfacesRandomHexError(t *testing.T) {
	sentinel := errors.New("entropy unavailable")
	stubRandomRead(t, func([]byte) (int, error) { return 0, sentinel })
	store := agent.NewImageStore(filepath.Join(t.TempDir(), "images"))

	msg := buildClipboardImageMsg(minimalPNG(t), "image/png", store)
	got, ok := msg.(clipboardImageMsg)
	if !ok {
		t.Fatalf("expected clipboardImageMsg, got %T", msg)
	}
	if !errors.Is(got.err, sentinel) {
		t.Fatalf("clipboardImageMsg.err = %v, want wrapping %v", got.err, sentinel)
	}
	if got.block.ID != "" {
		t.Errorf("block.ID = %q, want empty when identifier generation fails", got.block.ID)
	}
	if stored := store.All(); len(stored) != 0 {
		t.Errorf("store.All() = %+v, want nothing registered", stored)
	}
}
