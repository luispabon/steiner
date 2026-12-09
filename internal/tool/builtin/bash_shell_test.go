package builtin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStatPath(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "bash")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatalf("write file: %v", err)
	}
	tests := []struct {
		name    string
		path    string
		wantErr bool
	}{
		{name: "file", path: file},
		{name: "directory", path: dir, wantErr: true},
		{name: "missing", path: filepath.Join(dir, "absent"), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := statPath(tt.path)
			if tt.wantErr && err == nil {
				t.Fatalf("statPath(%q) = nil, want an error", tt.path)
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("statPath(%q) = %v, want nil", tt.path, err)
			}
		})
	}
}
