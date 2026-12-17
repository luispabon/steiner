package prompt

import "testing"

func TestNormalizeAssemblyPolicy(t *testing.T) {
	t.Parallel()

	defaults := DefaultAssemblyPolicy()
	tests := []struct {
		name    string
		policy  AssemblyPolicy
		want    AssemblyPolicy
		wantErr string
	}{
		{
			name:   "zero policy takes every default",
			policy: AssemblyPolicy{},
			want:   defaults,
		},
		{
			name:   "partial policy keeps the explicit budget",
			policy: AssemblyPolicy{Budgets: SourceBudgetModel{SkillBytes: 4096}},
			want: AssemblyPolicy{Budgets: SourceBudgetModel{
				ProjectContextBytes: fallbackProjectContextBudgetBytes,
				SkillBytes:          4096,
			}},
		},
		{
			name: "explicit budgets are preserved",
			policy: AssemblyPolicy{Budgets: SourceBudgetModel{
				ProjectContextBytes: 1234,
				SkillBytes:          5678,
			}},
			want: AssemblyPolicy{Budgets: SourceBudgetModel{
				ProjectContextBytes: 1234,
				SkillBytes:          5678,
			}},
		},
		{
			name:    "negative project budget is rejected",
			policy:  AssemblyPolicy{Budgets: SourceBudgetModel{ProjectContextBytes: -1}},
			wantErr: "assembly budgets must not be negative",
		},
		{
			name:    "negative skill budget is rejected",
			policy:  AssemblyPolicy{Budgets: SourceBudgetModel{SkillBytes: -1}},
			wantErr: "assembly budgets must not be negative",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := normalizeAssemblyPolicy(tt.policy)
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("normalizeAssemblyPolicy() error = %v, want %q", err, tt.wantErr)
				}
				if got != (AssemblyPolicy{}) {
					t.Errorf("normalizeAssemblyPolicy() policy = %+v, want zero policy on error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("normalizeAssemblyPolicy() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("normalizeAssemblyPolicy() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestValidateAssemblyPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		policy  AssemblyPolicy
		wantErr string
	}{
		{
			name:   "zero budgets are valid",
			policy: AssemblyPolicy{},
		},
		{
			name: "positive budgets are valid",
			policy: AssemblyPolicy{Budgets: SourceBudgetModel{
				ProjectContextBytes: 1,
				SkillBytes:          1,
			}},
		},
		{
			name:    "negative project budget is invalid",
			policy:  AssemblyPolicy{Budgets: SourceBudgetModel{ProjectContextBytes: -1}},
			wantErr: "assembly budgets must not be negative",
		},
		{
			name:    "negative skill budget is invalid",
			policy:  AssemblyPolicy{Budgets: SourceBudgetModel{SkillBytes: -1}},
			wantErr: "assembly budgets must not be negative",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := validateAssemblyPolicy(tt.policy)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("validateAssemblyPolicy() error = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("validateAssemblyPolicy() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateAssemblyOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		opts    AssemblyOptions
		wantErr string
	}{
		{
			name: "zero options are valid",
			opts: AssemblyOptions{},
		},
		{
			name: "positive project context budget is valid",
			opts: AssemblyOptions{ProjectContextBudgetBytes: 1},
		},
		{
			name:    "negative project context budget is invalid",
			opts:    AssemblyOptions{ProjectContextBudgetBytes: -1},
			wantErr: "project context budget must not be negative",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := validateAssemblyOptions(tt.opts)
			if tt.wantErr == "" {
				if err != nil {
					t.Errorf("validateAssemblyOptions() error = %v, want nil", err)
				}
				return
			}
			if err == nil || err.Error() != tt.wantErr {
				t.Errorf("validateAssemblyOptions() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}
