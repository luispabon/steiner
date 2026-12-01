package main

import (
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

func TestBuildRuntimeSandboxReusesSavedDecision(t *testing.T) {
	tests := []struct {
		name   string
		status string
		detail string
		want   string
	}{
		{
			name:   "bypassed preserves source",
			status: "bypassed",
			detail: config.SandboxDisabledByCLIUnsafe,
			want:   config.SandboxDisabledByCLIUnsafe,
		},
		{
			name:   "unavailable preserves prerequisite detail",
			status: "unavailable",
			detail: "bubblewrap prerequisite missing",
			want:   "bubblewrap prerequisite missing",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}
			sb, status, detail, err := buildRuntimeSandbox(&cfg, t.TempDir(), t.TempDir(), t.TempDir(), nil, runtimeBuildOptions{
				SandboxStatus: tt.status,
				SandboxDetail: tt.detail,
			})
			if err != nil {
				t.Fatalf("buildRuntimeSandbox() error = %v", err)
			}
			if sb != nil {
				t.Fatal("buildRuntimeSandbox() returned a sandbox, want saved non-active decision")
			}
			if status != tt.status {
				t.Errorf("status = %q, want %q", status, tt.status)
			}
			if detail != tt.want {
				t.Errorf("detail = %q, want %q", detail, tt.want)
			}
		})
	}
}
