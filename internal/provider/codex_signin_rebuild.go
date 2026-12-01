package provider

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// codexSignInRebuild holds a provider for an owner that outlives one run, such
// as the advisor runtime or a compaction fallback target. Its inner provider
// fails closed once the stored Codex sign-in changes identity, so the wrapper
// rebuilds it on next use.
type codexSignInRebuild struct {
	build func() (Provider, error)

	mu    sync.Mutex
	inner Provider
	// gen numbers the builds, so a mismatch from an older inner never retires a
	// newer one.
	gen uint64
	// stale marks inner as failed by a sign-in mismatch. It stays set until a
	// rebuild succeeds. inner is kept so capability queries still answer.
	stale bool
}

// NewCodexSignInRebuild returns a provider that obtains its inner provider from
// build. A call that fails with IsCodexSignInChanged returns that error
// unchanged, releases the inner provider, and makes the next call run build
// again, which resolves the stored sign-in afresh. No other error rebuilds.
// build runs once before NewCodexSignInRebuild returns, and its error is
// returned.
func NewCodexSignInRebuild(build func() (Provider, error)) (Provider, error) {
	inner, err := buildCodexInner(build)
	if err != nil {
		return nil, err
	}
	return &codexSignInRebuild{build: build, inner: inner, gen: 1}, nil
}

// buildCodexInner runs build and rejects a nil provider without error, because
// a nil inner would panic on the first call.
func buildCodexInner(build func() (Provider, error)) (Provider, error) {
	inner, err := build()
	if err != nil {
		return nil, err
	}
	if inner == nil {
		return nil, errors.New("build provider: builder returned nil provider")
	}
	return inner, nil
}

// callable returns the inner provider for the next call and its generation. It
// rebuilds a stale inner first, and a failed rebuild leaves the wrapper stale so
// the next call tries again.
func (p *codexSignInRebuild) callable() (Provider, uint64, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.stale {
		return p.inner, p.gen, nil
	}
	inner, err := buildCodexInner(p.build)
	if err != nil {
		return nil, 0, fmt.Errorf("rebuild provider after sign-in change: %w", err)
	}
	p.inner, p.gen, p.stale = inner, p.gen+1, false
	return inner, p.gen, nil
}

// retire marks generation gen stale and releases its connection, so the next
// call rebuilds. It does nothing if gen is already stale or no longer current.
func (p *codexSignInRebuild) retire(gen uint64) {
	p.mu.Lock()
	if p.gen != gen || p.stale {
		p.mu.Unlock()
		return
	}
	p.stale = true
	inner := p.inner
	p.mu.Unlock()
	// Released outside the lock: a release can wait for an in-flight request.
	ReleaseConnection(inner)
}

// active returns the current inner provider without rebuilding it. Capability
// queries use it because they cannot report a build error.
func (p *codexSignInRebuild) active() Provider {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inner
}

// ChatCompletion delegates to the current inner provider and retires it on a
// sign-in mismatch.
func (p *codexSignInRebuild) ChatCompletion(ctx context.Context, request ChatRequest) (ChatResponse, error) {
	inner, gen, err := p.callable()
	if err != nil {
		return ChatResponse{}, err
	}
	resp, err := inner.ChatCompletion(ctx, request)
	if IsCodexSignInChanged(err) {
		p.retire(gen)
	}
	return resp, err
}

// StreamChatCompletion delegates to the current inner provider and retires it on
// a sign-in mismatch, whether the mismatch fails setup or arrives on a chunk.
func (p *codexSignInRebuild) StreamChatCompletion(ctx context.Context, request ChatRequest) (<-chan ChatChunk, error) {
	inner, gen, err := p.callable()
	if err != nil {
		return nil, err
	}
	chunks, err := inner.StreamChatCompletion(ctx, request)
	if err != nil {
		if IsCodexSignInChanged(err) {
			p.retire(gen)
		}
		return nil, err
	}
	// Codex WebSocket streams report a failed dial on the chunk channel, so the
	// chunks are relayed to see the mismatch before the caller does.
	out := make(chan ChatChunk)
	go func() {
		defer close(out)
		for chunk := range chunks {
			if IsCodexSignInChanged(chunk.OriginalError) {
				p.retire(gen)
			}
			select {
			case out <- chunk:
			case <-ctx.Done():
			}
		}
	}()
	return out, nil
}

// SupportsUsageStats reports the current inner provider's usage support.
func (p *codexSignInRebuild) SupportsUsageStats() bool {
	return p.active().SupportsUsageStats()
}

// StatefulTranscript forwards IsStatefulTranscript to the current inner provider.
func (p *codexSignInRebuild) StatefulTranscript() bool {
	return IsStatefulTranscript(p.active())
}

// SupportsStatefulCompaction forwards SupportsStatefulCompaction to the current
// inner provider.
func (p *codexSignInRebuild) SupportsStatefulCompaction() bool {
	return SupportsStatefulCompaction(p.active())
}

// ReleaseConnection forwards to the current inner provider's ConnectionReleaser.
func (p *codexSignInRebuild) ReleaseConnection() {
	ReleaseConnection(p.active())
}

// CacheFingerprint forwards to the current inner provider. An inner provider
// without a fingerprint returns an error, which callers treat as not measured.
func (p *codexSignInRebuild) CacheFingerprint(ctx context.Context, request ChatRequest, stream bool, cacheableMessages, sharedMessages int) (WireCacheDiagnostics, error) {
	fingerprinter, ok := p.active().(CacheFingerprinter)
	if !ok {
		return WireCacheDiagnostics{}, errors.New("wire cache fingerprint is unavailable")
	}
	return fingerprinter.CacheFingerprint(ctx, request, stream, cacheableMessages, sharedMessages)
}
