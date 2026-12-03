package tui

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/output"
)

func TestRenderNoticeSegment(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		seg  contentSegment
		want string
	}{
		{name: "error glyph", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeError, text: "boom", noticeCount: 1}, want: "✗ boom\n"},
		{name: "warn glyph", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeWarn, text: "careful", noticeCount: 1}, want: "⚠ careful\n"},
		{name: "info glyph", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeInfo, text: "note", noticeCount: 1}, want: "○ note\n"},
		{name: "collapsed count suffix", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeError, text: "sub_agent rejected: x", noticeCount: 6}, want: "✗ sub_agent rejected: x ×6\n"},
		{name: "scoped warn names the agent", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeWarn, text: "provider reset", noticeScope: "child-45", noticeCount: 1}, want: "⚠ child-45 · provider reset\n"},
		{name: "scoped error names the agent", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeError, text: "tool failed", noticeScope: "child-46", noticeCount: 1}, want: "✗ child-46 · tool failed\n"},
		{name: "scoped info names the agent", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeInfo, text: "note", noticeScope: "child-47", noticeCount: 1}, want: "○ child-47 · note\n"},
		{name: "scoped collapse keeps agent and count", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeError, text: "sub_agent rejected: x", noticeScope: "child-45", noticeCount: 6}, want: "✗ child-45 · sub_agent rejected: x ×6\n"},
		{name: "blank scope renders unchanged", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeWarn, text: "careful", noticeScope: "  ", noticeCount: 1}, want: "⚠ careful\n"},
		{name: "scope stays on one line", seg: contentSegment{kind: segmentNotice, noticeSeverity: noticeWarn, text: "careful", noticeScope: "child-45\ninjected", noticeCount: 1}, want: "⚠ child-45 injected · careful\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newTestBuffer(t)
			if got := stripANSI(b.renderNoticeSegment(tt.seg)); got != tt.want {
				t.Fatalf("renderNoticeSegment() = %q, want %q", got, tt.want)
			}
		})
	}
}

// noticeLines renders the buffer at a fixed width and returns its non-blank
// lines with ANSI styling stripped.
func noticeLines(b *contentBuffer) []string {
	var lines []string
	for _, block := range b.blocks(80) {
		for _, line := range strings.Split(stripANSI(block), "\n") {
			if strings.TrimSpace(line) != "" {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

func TestNoticeDifferentScopesRenderSeparateAgentIDs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		severity noticeSeverity
		want     []string
	}{
		{
			name:     "warn",
			severity: noticeWarn,
			want:     []string{"⚠ child-45 · provider reset", "⚠ child-46 · provider reset"},
		},
		{
			name:     "error",
			severity: noticeError,
			want:     []string{"✗ child-45 · provider reset", "✗ child-46 · provider reset"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newTestBuffer(t)
			b.AppendNotice(tt.severity, "provider reset", "child-45")
			b.AppendNotice(tt.severity, "provider reset", "child-46")
			if len(b.segments) != 2 {
				t.Fatalf("segments = %d, want 2 because different scopes never collapse", len(b.segments))
			}
			if lines := noticeLines(b); !slices.Equal(lines, tt.want) {
				t.Fatalf("notice lines = %q, want %q", lines, tt.want)
			}
		})
	}
}

// TestNoticeEventsRenderAgentScope drives scoped events through the content
// buffer's event router and checks the rendered notice line: the agent prefix
// appears for child diagnostics and child stop-reason errors, and stays absent
// for unscoped notices.
func TestNoticeEventsRenderAgentScope(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		event output.Event
		want  []string
	}{
		{
			name: "scoped warning diagnostic names the agent",
			event: output.WithAgentScope(output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
				Severity: "warning",
				Message:  "provider reset",
			}), "child-45"),
			want: []string{"⚠ child-45 · provider reset"},
		},
		{
			name: "scoped error diagnostic names the agent",
			event: output.WithAgentScope(output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
				Severity: "error",
				Message:  "rate limited",
			}), "child-45"),
			want: []string{"✗ child-45 · rate limited"},
		},
		{
			name:  "scoped child stop reason error names the agent",
			event: output.WithAgentScope(output.NewStopReasonEvent(1, "error", errors.New("child aborted")), "child-45"),
			want:  []string{"✗ child-45 · child aborted"},
		},
		{
			name: "unscoped warning has no agent prefix",
			event: output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
				Severity: "warning",
				Message:  "provider reset",
			}),
			want: []string{"⚠ provider reset"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newTestBuffer(t)
			b.AppendEvent(tt.event)
			if lines := noticeLines(b); !slices.Equal(lines, tt.want) {
				t.Fatalf("notice lines = %q, want %q", lines, tt.want)
			}
		})
	}
}

func TestJoinSeparatorNoticeRuns(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		prev, next contentSegmentKind
		want       string
	}{
		{name: "notice after notice", prev: segmentNotice, next: segmentNotice, want: "\n"},
		{name: "notice after assistant", prev: segmentAssistantMarkdown, next: segmentNotice, want: "\n\n"},
		{name: "status after notice", prev: segmentNotice, next: segmentStatus, want: "\n\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := joinSeparator(tt.prev, tt.next); got != tt.want {
				t.Fatalf("joinSeparator() = %q, want %q", got, tt.want)
			}
		})
	}
}
