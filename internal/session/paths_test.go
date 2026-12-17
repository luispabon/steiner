package session

import (
	"path/filepath"
	"testing"
)

func TestDefaultStorePath(t *testing.T) {
	tests := []struct {
		name    string
		homeDir string
		want    string
	}{
		{
			name:    "joins home config steiner sessions",
			homeDir: "/home/user",
			want:    filepath.Join("/home/user", ".config", "steiner", "sessions"),
		},
		{
			name:    "empty home keeps the relative default",
			homeDir: "",
			want:    filepath.Join(".config", "steiner", "sessions"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := DefaultStorePath(tt.homeDir); got != tt.want {
				t.Errorf("DefaultStorePath(%q) = %q, want %q", tt.homeDir, got, tt.want)
			}
		})
	}
}
