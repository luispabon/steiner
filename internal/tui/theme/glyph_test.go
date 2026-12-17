package theme

import (
	"testing"

	"charm.land/lipgloss/v2"
)

func TestMarks(t *testing.T) {
	tests := []struct {
		name  string
		mark  func() string
		glyph string
		color string
	}{
		{name: "check mark", mark: CheckMark, glyph: "✔", color: Added},
		{name: "cross mark", mark: CrossMark, glyph: "✗", color: Removed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.mark()
			if visible := stripANSI(got); visible != tt.glyph {
				t.Fatalf("visible glyph = %q, want %q", visible, tt.glyph)
			}
			want := lipgloss.NewStyle().Foreground(lipgloss.Color(tt.color)).Render(tt.glyph)
			if got != want {
				t.Fatalf("rendered mark = %q, want %q", got, want)
			}
		})
	}
}
