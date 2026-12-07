package delegation

import (
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestVisionModelAlias(t *testing.T) {
	tests := []struct {
		name      string
		effective config.EffectiveModelAssignments
		want      string
	}{
		{
			name: "vision assignment trimmed",
			effective: config.EffectiveModelAssignments{
				DefaultModel: "profile-default",
				SubAgents:    map[string]string{"vision": "  sighted  "},
			},
			want: "sighted",
		},
		{
			name: "blank vision inherits trimmed default",
			effective: config.EffectiveModelAssignments{
				DefaultModel: "  profile-default  ",
				SubAgents:    map[string]string{"vision": "   "},
			},
			want: "profile-default",
		},
		{
			name:      "no assignments inherits parent",
			effective: config.EffectiveModelAssignments{},
			want:      "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := VisionModelAlias(tt.effective); got != tt.want {
				t.Fatalf("VisionModelAlias() = %q, want %q", got, tt.want)
			}
		})
	}
}
