package tui

import (
	"errors"
	"sync"
	"testing"

	"github.com/luispabon/steiner/internal/tui/theme"
)

// testMarkdownMemoCap bounds the test memo. The package renders about 800
// distinct keys, so the cap only trims unusual growth.
const testMarkdownMemoCap = 4096

// testMarkdownMemo serves keyed glamour renders to the whole test binary. A hit
// returns the string the real renderer produced for the same key.
var testMarkdownMemo = newTestMarkdownMemo()

type testMemo struct {
	mu  sync.Mutex
	out map[markdownMemoKey]string
}

func newTestMarkdownMemo() *testMemo {
	return &testMemo{out: make(map[markdownMemoKey]string)}
}

// render returns the cached output for k, or calls renderFn and caches its
// output. Errors are returned without caching.
func (m *testMemo) render(k markdownMemoKey, renderFn func() (string, error)) (string, error) {
	m.mu.Lock()
	cached, ok := m.out[k]
	m.mu.Unlock()
	if ok {
		return cached, nil
	}
	rendered, err := renderFn()
	if err != nil {
		return rendered, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.out) >= testMarkdownMemoCap {
		clear(m.out)
	}
	m.out[k] = rendered
	return rendered, nil
}

func (m *testMemo) has(k markdownMemoKey) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.out[k]
	return ok
}

func TestMarkdownMemoKeysByWidthStyleAndBlock(t *testing.T) {
	t.Parallel()
	m := newTestMarkdownMemo()
	variants := []struct {
		name string
		key  markdownMemoKey
	}{
		{"base", markdownMemoKey{width: 40, style: "amber", block: "text"}},
		{"width", markdownMemoKey{width: 80, style: "amber", block: "text"}},
		{"style", markdownMemoKey{width: 40, style: "blue", block: "text"}},
		{"block", markdownMemoKey{width: 40, style: "amber", block: "other"}},
	}
	for _, v := range variants {
		calls := 0
		renderFn := func() (string, error) {
			calls++
			return v.name, nil
		}
		for range 2 {
			got, err := m.render(v.key, renderFn)
			if err != nil {
				t.Fatalf("%s: render: %v", v.name, err)
			}
			if got != v.name {
				t.Errorf("%s: got %q, want %q", v.name, got, v.name)
			}
		}
		if calls != 1 {
			t.Errorf("%s: renderFn called %d times, want 1", v.name, calls)
		}
	}
}

func TestMarkdownMemoDoesNotCacheErrors(t *testing.T) {
	t.Parallel()
	m := newTestMarkdownMemo()
	key := markdownMemoKey{width: 40, style: "amber", block: "broken"}
	wantErr := errors.New("render failed")
	got, err := m.render(key, func() (string, error) { return "fallback", wantErr })
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if got != "fallback" {
		t.Errorf("got %q, want fallback", got)
	}
	if m.has(key) {
		t.Error("failed render was cached")
	}
}

// TestRenderMarkdownBlockMemoMatchesRealRenderer checks memo output against the
// uncached renderer for each width and style sheet, on a miss and on a hit.
func TestRenderMarkdownBlockMemoMatchesRealRenderer(t *testing.T) {
	t.Parallel()
	const block = "# Title\n\n**bold** and `code`\n\n- one\n- two\n\nA paragraph long enough to wrap at the narrow width used by these cases."
	cases := []struct {
		name     string
		width    int
		accent   string
		styleKey string
	}{
		{name: "narrow amber", width: 40, accent: theme.AccentAmber, styleKey: "test:amber"},
		{name: "wide amber", width: 100, accent: theme.AccentAmber, styleKey: "test:amber"},
		{name: "narrow blue", width: 40, accent: "#5599ff", styleKey: "test:blue"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := markdownBlockParams{
				block:      block,
				width:      tc.width,
				styleSheet: theme.BuildGlamourStyleSheet(tc.accent),
				styleKey:   tc.styleKey,
			}
			want, err := renderGlamourBlock(p)
			if err != nil {
				t.Fatalf("real render: %v", err)
			}
			for pass := range 2 { // first pass renders and stores, second is a hit
				got, err := renderMarkdownBlock(p)
				if err != nil {
					t.Fatalf("pass %d: %v", pass, err)
				}
				if got != want {
					t.Errorf("pass %d: memo output differs from real renderer\n got: %q\nwant: %q", pass, got, want)
				}
			}
			key := markdownMemoKey{width: tc.width - markdownRenderPadding, style: tc.styleKey, block: block}
			if !testMarkdownMemo.has(key) {
				t.Errorf("render for key %+v not stored in memo", key)
			}
		})
	}
}

// TestRenderMarkdownBlockBypassesMemoWithoutStyleKey checks that a render with no
// style key renders directly and is never stored.
func TestRenderMarkdownBlockBypassesMemoWithoutStyleKey(t *testing.T) {
	t.Parallel()
	const block = "unkeyed block text"
	p := markdownBlockParams{block: block, width: 60, styleSheet: theme.BuildGlamourStyleSheet(theme.AccentAmber)}
	want, err := renderGlamourBlock(p)
	if err != nil {
		t.Fatalf("real render: %v", err)
	}
	got, err := renderMarkdownBlock(p)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	if got != want {
		t.Errorf("output differs from real renderer\n got: %q\nwant: %q", got, want)
	}
	if testMarkdownMemo.has(markdownMemoKey{width: 56, block: block}) {
		t.Error("unkeyed render was stored in memo")
	}
}
