package delegation

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsGitWorktreeRemovalMissingPath(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil", err: nil, want: false},
		{
			name: "not a working tree",
			err:  errors.New("git worktree remove: exit status 128: fatal: not a working tree"),
			want: true,
		},
		{
			name: "is not a working tree",
			err:  errors.New("git worktree remove: exit status 128: fatal: '/tmp/x' is not a working tree"),
			want: true,
		},
		{
			name: "is not a valid working tree",
			err:  errors.New("git worktree remove: exit status 128: fatal: '/tmp/x' is not a valid working tree"),
			want: true,
		},
		{
			name: "wrapped missing path error",
			err:  fmt.Errorf("remove worktree: %w", errors.New("fatal: not a working tree")),
			want: true,
		},
		{
			name: "unrelated git error",
			err:  errors.New("git worktree remove: exit status 128: fatal: validation failed, cannot remove working tree"),
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isGitWorktreeRemovalMissingPath(tt.err); got != tt.want {
				t.Errorf("isGitWorktreeRemovalMissingPath(%v) = %t, want %t", tt.err, got, tt.want)
			}
		})
	}
}
