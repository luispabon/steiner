package oneshot

import "testing"

func TestValidateSelectionCombinations(t *testing.T) {
	const (
		errURLRetry          = "--url cannot be combined with --retry"
		errURLNeedsResolve   = "--url requires --resolve"
		errRetryNeedsResolve = "--retry requires --resolve"
		errListResume        = "--list cannot be combined with --resume"
		errListResolve       = "--list cannot be combined with --resolve"
		errListTask          = "--list does not take a task"
		errResumeResolve     = "--resume cannot be combined with --resolve"
		errResumeTask        = "--resume cannot be combined with a task"
		errResumeID          = "--resume requires a run id"
		errResolveTask       = "--resolve cannot be combined with a task"
		errResolveOutcome    = "--resolve requires exactly one of --url or --retry"
		errNoMode            = "oneshot requires a task, --resume <id>, --list, or --resolve <id>"
	)
	tests := []struct {
		name    string
		sel     RunSelection
		want    RunMode
		wantErr string
	}{
		{
			name: "task only",
			sel:  RunSelection{Task: "Build parser"},
			want: RunModeTask,
		},
		{
			name:    "no mode",
			sel:     RunSelection{},
			wantErr: errNoMode,
		},
		{
			name:    "no mode with an empty task argument",
			sel:     RunSelection{TaskArgs: true},
			wantErr: errNoMode,
		},
		{
			name: "list only",
			sel:  RunSelection{List: true},
			want: RunModeList,
		},
		{
			name:    "list with resume",
			sel:     RunSelection{List: true, ResumeSet: true, ResumeID: "run-1"},
			wantErr: errListResume,
		},
		{
			name:    "list with resolve",
			sel:     RunSelection{List: true, ResolveSet: true, ResolveID: "run-1", URLSet: true},
			wantErr: errListResolve,
		},
		{
			name:    "list with task",
			sel:     RunSelection{List: true, Task: "Build parser", TaskArgs: true},
			wantErr: errListTask,
		},
		{
			name:    "list rejects even an empty task argument",
			sel:     RunSelection{List: true, TaskArgs: true},
			wantErr: errListTask,
		},
		{
			name:    "list reports resume before resolve and task",
			sel:     RunSelection{List: true, ResumeSet: true, ResolveSet: true, TaskArgs: true},
			wantErr: errListResume,
		},
		{
			name:    "list reports resolve before task",
			sel:     RunSelection{List: true, ResolveSet: true, URLSet: true, TaskArgs: true},
			wantErr: errListResolve,
		},
		{
			name: "resume only",
			sel:  RunSelection{ResumeSet: true, ResumeID: "run-1"},
			want: RunModeResume,
		},
		{
			name: "resume accepts an empty task argument",
			sel:  RunSelection{ResumeSet: true, ResumeID: "run-1", TaskArgs: true},
			want: RunModeResume,
		},
		{
			name:    "resume with resolve",
			sel:     RunSelection{ResumeSet: true, ResumeID: "run-1", ResolveSet: true, RetrySet: true},
			wantErr: errResumeResolve,
		},
		{
			name:    "resume with task",
			sel:     RunSelection{ResumeSet: true, ResumeID: "run-1", Task: "Build parser"},
			wantErr: errResumeTask,
		},
		{
			name:    "resume with blank run id",
			sel:     RunSelection{ResumeSet: true, ResumeID: "   "},
			wantErr: errResumeID,
		},
		{
			name:    "resume with empty run id",
			sel:     RunSelection{ResumeSet: true},
			wantErr: errResumeID,
		},
		{
			name:    "resume reports resolve before task",
			sel:     RunSelection{ResumeSet: true, ResolveSet: true, Task: "Build parser"},
			wantErr: errResumeResolve,
		},
		{
			name: "resolve with url",
			sel:  RunSelection{ResolveSet: true, ResolveID: "run-1", URLSet: true, ResolveURL: "https://example.com/pr/1"},
			want: RunModeResolve,
		},
		{
			name: "resolve accepts an empty task argument",
			sel:  RunSelection{ResolveSet: true, ResolveID: "run-1", URLSet: true, ResolveURL: "https://example.com/pr/1", TaskArgs: true},
			want: RunModeResolve,
		},
		{
			name: "resolve with retry",
			sel:  RunSelection{ResolveSet: true, ResolveID: "run-1", RetrySet: true, Retry: true},
			want: RunModeResolve,
		},
		{
			name:    "resolve with task",
			sel:     RunSelection{ResolveSet: true, ResolveID: "run-1", URLSet: true, Task: "Build parser"},
			wantErr: errResolveTask,
		},
		{
			name:    "resolve without outcome",
			sel:     RunSelection{ResolveSet: true, ResolveID: "run-1"},
			wantErr: errResolveOutcome,
		},
		{
			name:    "url without resolve",
			sel:     RunSelection{URLSet: true, ResolveURL: "https://example.com/pr/1"},
			wantErr: errURLNeedsResolve,
		},
		{
			name:    "retry without resolve",
			sel:     RunSelection{RetrySet: true, Retry: true},
			wantErr: errRetryNeedsResolve,
		},
		{
			name:    "url and retry with resolve",
			sel:     RunSelection{ResolveSet: true, ResolveID: "run-1", URLSet: true, RetrySet: true, Retry: true},
			wantErr: errURLRetry,
		},
		{
			name:    "url and retry without resolve",
			sel:     RunSelection{URLSet: true, RetrySet: true, Retry: true},
			wantErr: errURLRetry,
		},
		{
			name:    "outcome rules are checked before list conflicts",
			sel:     RunSelection{List: true, ResumeSet: true, URLSet: true},
			wantErr: errURLNeedsResolve,
		},
		{
			name:    "outcome rules are checked before the resolve task conflict",
			sel:     RunSelection{ResolveSet: true, Task: "Build parser", URLSet: true, RetrySet: true},
			wantErr: errURLRetry,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateSelection(tt.sel)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("ValidateSelection() error = nil, want %q", tt.wantErr)
				}
				if err.Error() != tt.wantErr {
					t.Errorf("ValidateSelection() error = %q, want %q", err, tt.wantErr)
				}
				if got != "" {
					t.Errorf("ValidateSelection() mode = %q, want empty on error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateSelection() error = %v, want nil", err)
			}
			if got != tt.want {
				t.Errorf("ValidateSelection() mode = %q, want %q", got, tt.want)
			}
		})
	}
}
