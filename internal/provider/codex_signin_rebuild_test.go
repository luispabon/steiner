package provider

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// signInRebuildFake is a Provider whose calls fail with err, with setupErr for
// stream setup, and whose connection releases are counted.
type signInRebuildFake struct {
	err      error
	setupErr error
	releases atomic.Int32
}

func (f *signInRebuildFake) ChatCompletion(context.Context, ChatRequest) (ChatResponse, error) {
	return ChatResponse{}, f.err
}

// StreamChatCompletion reports err on the chunk channel, as the Codex WebSocket
// transport does, unless setupErr fails the call first.
func (f *signInRebuildFake) StreamChatCompletion(context.Context, ChatRequest) (<-chan ChatChunk, error) {
	if f.setupErr != nil {
		return nil, f.setupErr
	}
	out := make(chan ChatChunk, 1)
	chunk := ChatChunk{Done: true}
	if f.err != nil {
		chunk.Error, chunk.OriginalError = f.err.Error(), f.err
	}
	out <- chunk
	close(out)
	return out, nil
}

func (*signInRebuildFake) SupportsUsageStats() bool { return true }

func (f *signInRebuildFake) ReleaseConnection() { f.releases.Add(1) }

// signInCapabilityFake adds the optional capabilities that callers type-assert.
type signInCapabilityFake struct {
	signInRebuildFake
}

func (*signInCapabilityFake) StatefulTranscript() bool { return true }

func (*signInCapabilityFake) SupportsStatefulCompaction() bool { return true }

func (*signInCapabilityFake) CacheFingerprint(context.Context, ChatRequest, bool, int, int) (WireCacheDiagnostics, error) {
	return WireCacheDiagnostics{ToolCount: 7}, nil
}

// signInMismatch is the error a Codex WebSocket dial returns after a sign-in
// change, wrapped the way the call path wraps it.
func signInMismatch() error {
	return fmt.Errorf("dial: %w", errCodexSignInChanged)
}

// TestCodexSignInRebuildOnlyTypedMismatchRebuilds proves only a sign-in mismatch
// rebuilds on next use. Resolver failures, credential failures, cancellations
// and other errors keep the current provider.
func TestCodexSignInRebuildOnlyTypedMismatchRebuilds(t *testing.T) {
	tests := []struct {
		name        string
		err         error
		wantRebuild bool
	}{
		{name: "sign-in mismatch", err: signInMismatch(), wantRebuild: true},
		{name: "resolver failure", err: newWSAuthError(errors.New("refresh failed"), "resolving the stored Codex sign-in failed")},
		{name: "credential without token", err: newWSAuthError(errCodexSignInNoToken, errCodexSignInNoToken.Error())},
		{name: "cancellation", err: context.Canceled},
		{name: "other error", err: errors.New("boom")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var builds atomic.Int32
			p, err := NewCodexSignInRebuild(func() (Provider, error) {
				if builds.Add(1) > 1 {
					return &signInRebuildFake{}, nil
				}
				return &signInRebuildFake{err: tt.err}, nil
			})
			if err != nil {
				t.Fatalf("NewCodexSignInRebuild: %v", err)
			}

			if _, err := p.ChatCompletion(context.Background(), ChatRequest{}); !errors.Is(err, tt.err) {
				t.Fatalf("first call error = %v, want %v unchanged", err, tt.err)
			}
			_, err = p.ChatCompletion(context.Background(), ChatRequest{})
			if tt.wantRebuild {
				if err != nil {
					t.Errorf("call after rebuild: %v", err)
				}
			} else if !errors.Is(err, tt.err) {
				t.Errorf("call without rebuild: error = %v, want %v", err, tt.err)
			}

			want := int32(1)
			if tt.wantRebuild {
				want = 2
			}
			if got := builds.Load(); got != want {
				t.Errorf("builds = %d, want %d", got, want)
			}
		})
	}
}

// TestCodexSignInRebuildReleasesStaleInner proves the mismatched provider
// releases its connection, and the rebuilt provider is left alone.
func TestCodexSignInRebuildReleasesStaleInner(t *testing.T) {
	stale := &signInRebuildFake{err: signInMismatch()}
	fresh := &signInRebuildFake{}
	var builds atomic.Int32
	p, err := NewCodexSignInRebuild(func() (Provider, error) {
		if builds.Add(1) == 1 {
			return stale, nil
		}
		return fresh, nil
	})
	if err != nil {
		t.Fatalf("NewCodexSignInRebuild: %v", err)
	}

	if _, err := p.ChatCompletion(context.Background(), ChatRequest{}); !IsCodexSignInChanged(err) {
		t.Fatalf("first call error = %v, want a sign-in change", err)
	}
	if got := stale.releases.Load(); got != 1 {
		t.Errorf("stale releases = %d, want 1", got)
	}
	if _, err := p.ChatCompletion(context.Background(), ChatRequest{}); err != nil {
		t.Fatalf("call after rebuild: %v", err)
	}
	if got := fresh.releases.Load(); got != 0 {
		t.Errorf("fresh releases = %d, want 0", got)
	}
}

// TestCodexSignInRebuildRealMismatchRebuildsOnNextUse drives the real Codex
// WebSocket provider through the wrapper: the build-time identity no longer
// matches the stored sign-in, so the first call fails before any dial, and the
// next call builds from the current sign-in and dials once.
func TestCodexSignInRebuildRealMismatchRebuildsOnNextUse(t *testing.T) {
	server := newWSDialRecorder(t)
	headers := map[string]string{"ChatGPT-Account-ID": "acct-123"}
	signIn := CodexSignInIdentity{AccountID: "acct-123"}
	var builds atomic.Int32
	p, err := NewCodexSignInRebuild(func() (Provider, error) {
		if builds.Add(1) == 1 {
			return newDialAuthWSProvider(t, server.wsURL(), headers, signIn, func(context.Context) (CodexAuth, error) {
				return CodexAuth{AccessToken: "token-other-account", AccountID: "acct-999"}, nil
			}), nil
		}
		return newDialAuthWSProvider(t, server.wsURL(), headers, signIn, func(context.Context) (CodexAuth, error) {
			return CodexAuth{AccessToken: "token-acct-123", AccountID: "acct-123"}, nil
		}), nil
	})
	if err != nil {
		t.Fatalf("NewCodexSignInRebuild: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := p.ChatCompletion(ctx, wsAuthRequest()); !IsCodexSignInChanged(err) {
		t.Fatalf("first ChatCompletion error = %v, want a sign-in change", err)
	}
	if got := server.dialCount(); got != 0 {
		t.Fatalf("dial count after mismatch = %d, want 0", got)
	}

	if _, err := p.ChatCompletion(ctx, wsAuthRequest()); err != nil {
		t.Fatalf("ChatCompletion after rebuild: %v", err)
	}
	if got := builds.Load(); got != 2 {
		t.Errorf("builds = %d, want 2", got)
	}
	if got := server.dialCount(); got != 1 {
		t.Fatalf("dial count = %d, want 1", got)
	}
	if got := server.dialHeaders(0).Get("Authorization"); got != "Bearer token-acct-123" {
		t.Errorf("Authorization = %q, want the rebuilt sign-in's token", got)
	}
}

// TestCodexSignInRebuildStreamMismatchRebuildsOnNextUse proves a mismatch on a
// stream, whether it fails setup or arrives on the chunk channel, retires the
// inner provider before the caller sees the error.
func TestCodexSignInRebuildStreamMismatchRebuildsOnNextUse(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		setupErr error
	}{
		{name: "setup", setupErr: signInMismatch()},
		{name: "chunk", err: signInMismatch()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var builds atomic.Int32
			first := &signInRebuildFake{err: tt.err, setupErr: tt.setupErr}
			p, err := NewCodexSignInRebuild(func() (Provider, error) {
				if builds.Add(1) == 1 {
					return first, nil
				}
				return &signInRebuildFake{}, nil
			})
			if err != nil {
				t.Fatalf("NewCodexSignInRebuild: %v", err)
			}

			var sawMismatch bool
			chunks, err := p.StreamChatCompletion(context.Background(), ChatRequest{})
			if err != nil {
				sawMismatch = IsCodexSignInChanged(err)
			} else {
				for chunk := range chunks {
					sawMismatch = sawMismatch || IsCodexSignInChanged(chunk.OriginalError)
				}
			}
			if !sawMismatch {
				t.Fatal("first stream did not report a sign-in change")
			}

			chunks, err = p.StreamChatCompletion(context.Background(), ChatRequest{})
			if err != nil {
				t.Fatalf("stream after rebuild: %v", err)
			}
			for chunk := range chunks {
				if chunk.Error != "" {
					t.Errorf("stream after rebuild chunk error = %q", chunk.Error)
				}
			}
			if got := builds.Load(); got != 2 {
				t.Errorf("builds = %d, want 2", got)
			}
			if got := first.releases.Load(); got != 1 {
				t.Errorf("stale releases = %d, want 1", got)
			}
		})
	}
}

// TestCodexSignInRebuildFailedRebuildRetries proves a failed rebuild is reported
// and the next call tries to build again.
func TestCodexSignInRebuildFailedRebuildRetries(t *testing.T) {
	buildErr := errors.New("no stored sign-in")
	var builds atomic.Int32
	p, err := NewCodexSignInRebuild(func() (Provider, error) {
		switch builds.Add(1) {
		case 1:
			return &signInRebuildFake{err: signInMismatch()}, nil
		case 2:
			return nil, buildErr
		default:
			return &signInRebuildFake{}, nil
		}
	})
	if err != nil {
		t.Fatalf("NewCodexSignInRebuild: %v", err)
	}

	if _, err := p.ChatCompletion(context.Background(), ChatRequest{}); !IsCodexSignInChanged(err) {
		t.Fatalf("first call error = %v, want a sign-in change", err)
	}
	if _, err := p.ChatCompletion(context.Background(), ChatRequest{}); !errors.Is(err, buildErr) {
		t.Fatalf("rebuild error = %v, want the build error", err)
	}
	if _, err := p.ChatCompletion(context.Background(), ChatRequest{}); err != nil {
		t.Fatalf("call after failed rebuild: %v", err)
	}
	if got := builds.Load(); got != 3 {
		t.Errorf("builds = %d, want 3", got)
	}
}

// TestCodexSignInRebuildNewRejectsBuildFailure proves the initial build's error
// is returned, and a nil provider is rejected instead of panicking on use.
func TestCodexSignInRebuildNewRejectsBuildFailure(t *testing.T) {
	buildErr := errors.New("build failed")
	if _, err := NewCodexSignInRebuild(func() (Provider, error) { return nil, buildErr }); !errors.Is(err, buildErr) {
		t.Errorf("build error = %v, want %v", err, buildErr)
	}
	if _, err := NewCodexSignInRebuild(func() (Provider, error) { return nil, nil }); err == nil {
		t.Error("nil provider error = nil, want an error")
	}
}

// TestCodexSignInRebuildForwardsOptionalInterfaces proves the wrapper reports
// the inner provider's optional capabilities and forwards connection release.
func TestCodexSignInRebuildForwardsOptionalInterfaces(t *testing.T) {
	t.Run("capabilities", func(t *testing.T) {
		inner := &signInCapabilityFake{}
		p, err := NewCodexSignInRebuild(func() (Provider, error) { return inner, nil })
		if err != nil {
			t.Fatalf("NewCodexSignInRebuild: %v", err)
		}

		if !p.SupportsUsageStats() {
			t.Error("SupportsUsageStats = false, want the inner provider's true")
		}
		if !IsStatefulTranscript(p) {
			t.Error("IsStatefulTranscript = false, want the inner provider's true")
		}
		if !SupportsStatefulCompaction(p) {
			t.Error("SupportsStatefulCompaction = false, want the inner provider's true")
		}
		fingerprinter, ok := p.(CacheFingerprinter)
		if !ok {
			t.Fatal("wrapper does not implement CacheFingerprinter")
		}
		diagnostics, err := fingerprinter.CacheFingerprint(context.Background(), ChatRequest{}, false, 0, 0)
		if err != nil || diagnostics.ToolCount != 7 {
			t.Errorf("CacheFingerprint = %+v, %v, want the inner provider's diagnostics", diagnostics, err)
		}

		ReleaseConnection(p)
		if got := inner.releases.Load(); got != 1 {
			t.Errorf("releases = %d, want 1 forwarded", got)
		}
	})

	t.Run("without capabilities", func(t *testing.T) {
		inner := &signInRebuildFake{}
		p, err := NewCodexSignInRebuild(func() (Provider, error) { return inner, nil })
		if err != nil {
			t.Fatalf("NewCodexSignInRebuild: %v", err)
		}

		if IsStatefulTranscript(p) || SupportsStatefulCompaction(p) {
			t.Error("wrapper reports stateful capabilities the inner provider lacks")
		}
		fingerprinter, ok := p.(CacheFingerprinter)
		if !ok {
			t.Fatal("wrapper does not implement CacheFingerprinter")
		}
		if _, err := fingerprinter.CacheFingerprint(context.Background(), ChatRequest{}, false, 0, 0); err == nil {
			t.Error("CacheFingerprint error = nil, want unavailable for an inner provider without it")
		}

		ReleaseConnection(p)
		if got := inner.releases.Load(); got != 1 {
			t.Errorf("releases = %d, want 1 forwarded", got)
		}
	})
}

// TestCodexSignInRebuildConcurrentCalls runs calls that all fail with a mismatch
// from several goroutines, so the race detector checks the rebuild state.
func TestCodexSignInRebuildConcurrentCalls(t *testing.T) {
	p, err := NewCodexSignInRebuild(func() (Provider, error) {
		return &signInRebuildFake{err: signInMismatch()}, nil
	})
	if err != nil {
		t.Fatalf("NewCodexSignInRebuild: %v", err)
	}

	var wg sync.WaitGroup
	for range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := p.ChatCompletion(context.Background(), ChatRequest{}); !IsCodexSignInChanged(err) {
				t.Errorf("ChatCompletion error = %v, want a sign-in change", err)
			}
		}()
	}
	wg.Wait()
}
