package config

import "testing"

func TestSelectedModelRef(t *testing.T) {
	tests := []struct {
		name     string
		active   string
		fallback string
		want     string
	}{
		{name: "active set", active: "worker", fallback: "router", want: "worker"},
		{name: "active trimmed", active: "  worker\t", fallback: "router", want: "worker"},
		{name: "whitespace active falls back", active: "  \t", fallback: "router", want: "router"},
		{name: "fallback trimmed", active: "", fallback: " router ", want: "router"},
		{name: "both empty", active: "", fallback: "", want: ""},
		{name: "whitespace fallback only", active: " \n", fallback: " \t ", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			effective := EffectiveModelAssignments{
				ActiveOrchestratorModel: tt.active,
				DefaultModel:            tt.fallback,
			}
			if got := SelectedModelRef(effective); got != tt.want {
				t.Errorf("SelectedModelRef() = %q, want %q", got, tt.want)
			}
		})
	}
}
