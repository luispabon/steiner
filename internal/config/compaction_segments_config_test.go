package config

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

// compactionSegmentsLoad loads the config with a trusted project layer holding
// project, so overrides are visible against the defaults.
func compactionSegmentsLoad(t *testing.T, project string) (Config, error) {
	t.Helper()
	dir := t.TempDir()
	if project != "" {
		writeProjectConfig(t, dir, project)
	}
	return Load(LoadOptions{
		WorkingDir:   dir,
		HomeDir:      dir,
		Env:          map[string]string{},
		ProjectTrust: ProjectTrustTrusted,
	})
}

func TestDefaultConfigCompactionSegments(t *testing.T) {
	want := SegmentedCompactionPolicy{MaxSegments: 8, MaxChainPercent: 12.5, MaxPostCompactionPercent: 50}
	if got := DefaultSegmentedCompactionPolicy(); got != want {
		t.Fatalf("DefaultSegmentedCompactionPolicy() = %+v, want %+v", got, want)
	}

	cfg, err := compactionSegmentsLoad(t, "")
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	if got := cfg.ContextManagement.CompactionSegments; got != want {
		t.Fatalf("context_management.compaction_segments = %+v, want %+v", got, want)
	}
}

func TestCompactionSegmentsProjectLayerFieldMerge(t *testing.T) {
	tests := []struct {
		name    string
		project string
		want    SegmentedCompactionPolicy
	}{
		{
			name: "no override keeps defaults",
			want: SegmentedCompactionPolicy{MaxSegments: 8, MaxChainPercent: 12.5, MaxPostCompactionPercent: 50},
		},
		{
			name:    "max_count only",
			project: "context_management:\n  compaction_segments:\n    max_count: 4\n",
			want:    SegmentedCompactionPolicy{MaxSegments: 4, MaxChainPercent: 12.5, MaxPostCompactionPercent: 50},
		},
		{
			name:    "max_chain_percent only",
			project: "context_management:\n  compaction_segments:\n    max_chain_percent: 25\n",
			want:    SegmentedCompactionPolicy{MaxSegments: 8, MaxChainPercent: 25, MaxPostCompactionPercent: 50},
		},
		{
			name:    "max_post_compaction_percent only",
			project: "context_management:\n  compaction_segments:\n    max_post_compaction_percent: 80\n",
			want:    SegmentedCompactionPolicy{MaxSegments: 8, MaxChainPercent: 12.5, MaxPostCompactionPercent: 80},
		},
		{
			name:    "all fields",
			project: "context_management:\n  compaction_segments:\n    max_count: 2\n    max_chain_percent: 10\n    max_post_compaction_percent: 40\n",
			want:    SegmentedCompactionPolicy{MaxSegments: 2, MaxChainPercent: 10, MaxPostCompactionPercent: 40},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := compactionSegmentsLoad(t, tt.project)
			if err != nil {
				t.Fatalf("Load() error = %v, want nil", err)
			}
			if got := cfg.ContextManagement.CompactionSegments; got != tt.want {
				t.Fatalf("context_management.compaction_segments = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// TestCompactionSegmentsLayeredMerge proves the global and project layers merge
// per field: each layer overrides only the threshold it sets, and an untouched
// threshold keeps its default.
func TestCompactionSegmentsLayeredMerge(t *testing.T) {
	dir := t.TempDir()
	globalDir := filepath.Join(dir, ".config", "steiner")
	mustMkdirAll(t, globalDir)
	writeFile(t, filepath.Join(globalDir, "config.yaml"), "context_management:\n  compaction_segments:\n    max_count: 4\n")
	writeProjectConfig(t, dir, "context_management:\n  compaction_segments:\n    max_chain_percent: 25\n")

	cfg, err := Load(LoadOptions{
		WorkingDir:   dir,
		HomeDir:      dir,
		Env:          map[string]string{},
		ProjectTrust: ProjectTrustTrusted,
	})
	if err != nil {
		t.Fatalf("Load() error = %v, want nil", err)
	}
	want := SegmentedCompactionPolicy{MaxSegments: 4, MaxChainPercent: 25, MaxPostCompactionPercent: 50}
	if got := cfg.ContextManagement.CompactionSegments; got != want {
		t.Fatalf("context_management.compaction_segments = %+v, want %+v", got, want)
	}
}

func TestCompactionSegmentsValidationBounds(t *testing.T) {
	const prefix = "context_management:\n  compaction_segments:\n"
	maxCountErr := "invalid config: " + fmt.Sprintf(compactionSegmentsMaxCountFormat, maxSegmentCount)
	chainPercentErr := "invalid config: " + compactionSegmentsMaxChainPercentMessage
	postPercentErr := "invalid config: " + compactionSegmentsMaxPostCompactionMessage
	tests := []struct {
		name    string
		field   string
		wantErr string
	}{
		{name: "max_count low bound accepted", field: "    max_count: 1\n"},
		{name: "max_count high bound accepted", field: "    max_count: 64\n"},
		{name: "max_count zero rejected", field: "    max_count: 0\n", wantErr: maxCountErr},
		{name: "max_count negative rejected", field: "    max_count: -1\n", wantErr: maxCountErr},
		{name: "max_count above max rejected", field: "    max_count: 65\n", wantErr: maxCountErr},
		{name: "max_chain_percent full budget accepted", field: "    max_chain_percent: 100\n"},
		{name: "max_chain_percent zero rejected", field: "    max_chain_percent: 0\n", wantErr: chainPercentErr},
		{name: "max_chain_percent negative rejected", field: "    max_chain_percent: -0.5\n", wantErr: chainPercentErr},
		{name: "max_chain_percent above 100 rejected", field: "    max_chain_percent: 100.5\n", wantErr: chainPercentErr},
		{name: "max_chain_percent NaN rejected", field: "    max_chain_percent: .nan\n", wantErr: chainPercentErr},
		{name: "max_chain_percent infinity rejected", field: "    max_chain_percent: .inf\n", wantErr: chainPercentErr},
		{name: "max_post_compaction_percent full budget accepted", field: "    max_post_compaction_percent: 100\n"},
		{name: "max_post_compaction_percent zero rejected", field: "    max_post_compaction_percent: 0\n", wantErr: postPercentErr},
		{name: "max_post_compaction_percent negative rejected", field: "    max_post_compaction_percent: -1\n", wantErr: postPercentErr},
		{name: "max_post_compaction_percent above 100 rejected", field: "    max_post_compaction_percent: 100.1\n", wantErr: postPercentErr},
		{name: "max_post_compaction_percent NaN rejected", field: "    max_post_compaction_percent: .nan\n", wantErr: postPercentErr},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := compactionSegmentsLoad(t, prefix+tt.field)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load() error = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("Load() error = nil, want %q", tt.wantErr)
			}
			if err.Error() != tt.wantErr {
				t.Fatalf("Load() error = %q, want %q", err.Error(), tt.wantErr)
			}
		})
	}
}

func TestCompactionSegmentsRejectsNonThresholdKeys(t *testing.T) {
	tests := []struct {
		name      string
		project   string
		wantField string
	}{
		{
			name:      "enabled rejected",
			project:   "context_management:\n  compaction_segments:\n    enabled: true\n",
			wantField: "enabled",
		},
		{
			name:      "unknown key rejected",
			project:   "context_management:\n  compaction_segments:\n    max_segment_count: 4\n",
			wantField: "max_segment_count",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := compactionSegmentsLoad(t, tt.project)
			if err == nil {
				t.Fatalf("Load() error = nil, want unknown field %q", tt.wantField)
			}
			if !strings.Contains(err.Error(), tt.wantField) {
				t.Fatalf("Load() error = %q, want it to mention %q", err.Error(), tt.wantField)
			}
		})
	}
}
