package config

import "testing"

func TestProjectContextWarnings(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want []string
	}{
		{
			name: "max_tokens unset yields no warnings",
			cfg:  Config{},
			want: nil,
		},
		{
			name: "max_tokens set yields one warning",
			cfg:  Config{ProjectContext: ProjectContextConfig{MaxTokens: 64}},
			want: []string{"project_context.max_tokens is deprecated; use max_bytes (converted as max_tokens x 4)"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ProjectContextWarnings(tt.cfg)
			if len(got) != len(tt.want) {
				t.Fatalf("warnings = %v, want %v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Fatalf("warnings = %v, want %v", got, tt.want)
				}
			}
		})
	}
}
