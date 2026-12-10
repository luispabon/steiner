//go:build windows

package lsp

import (
	"context"
	"os"
	"testing"
)

// TestNewTransportKeepsWrapperResourcesUntilServerExits pins the Windows
// transfer: newTransport hands the wrapper release to the sole Wait goroutine,
// so a live session still owns its wrapper resources and shutdown releases them
// exactly once, after the process is reaped rather than at Start.
func TestNewTransportKeepsWrapperResourcesUntilServerExits(t *testing.T) {
	t.Parallel()

	rec := newReleaseRecorder()
	wrap, release := newFakeWrapper(rec, "")

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	s, err := newTransport(ctx, ctx, TransportSpec{
		Command:  os.Args[0],
		Args:     []string{"-test.run=TestLSPHelperProcess"},
		Env:      append(os.Environ(), helperEnv+"=lsp"),
		RootPath: t.TempDir(),
		Wrap:     wrap,
		Release:  release,
	})
	if err != nil {
		t.Fatalf("newTransport: %v", err)
	}

	// The handshake completed and the server is still running, so nothing may be
	// released yet.
	if calls, wrongKey := rec.state(); calls != 0 || wrongKey != 0 {
		t.Fatalf("wrapper releases while the server runs = %d (keyed to the wrong command: %d), want 0", calls, wrongKey)
	}

	closeCtx, cancelClose := context.WithTimeout(context.Background(), testTimeout)
	defer cancelClose()
	if err := s.Close(closeCtx); err != nil {
		t.Fatalf("close session: %v", err)
	}
	rec.checkRelease(t)
}
