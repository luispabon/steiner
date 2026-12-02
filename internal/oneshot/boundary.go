package oneshot

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// BoundaryError reports why a phase boundary check failed.
type BoundaryError struct {
	Phase            Phase
	MissingArtifacts []string
	DirtyPaths       []string
}

func (e *BoundaryError) Error() string {
	parts := make([]string, 0, 2)
	if len(e.MissingArtifacts) > 0 {
		parts = append(parts, fmt.Sprintf("missing artifacts: %s", strings.Join(e.MissingArtifacts, ", ")))
	}
	if len(e.DirtyPaths) > 0 {
		parts = append(parts, fmt.Sprintf("dirty tree entries: %s", strings.Join(e.DirtyPaths, ", ")))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("phase %s boundary failed", e.Phase)
	}
	return fmt.Sprintf("phase %s boundary failed: %s", e.Phase, strings.Join(parts, "; "))
}

// requiredArtifactsForPhase returns the planning artifacts that must exist on
// disk once the given phase completes. Artifacts accumulate across phases: the
// plan phase produces overview.md and plan.yaml, implement adds execution.md,
// and review adds review.md.
//
// The check runs after the phase runner returns, so it always describes a
// completed phase: a resumed implement run must produce execution.md exactly
// like a fresh one, otherwise the later review boundary fails on the missing
// artifact. Resume only relaxes requirements before a phase starts (a run
// interrupted before execution.md was written can still re-enter implement);
// see docs/internals/oneshot.md "Mid-implement resume".
func requiredArtifactsForPhase(phase Phase, planningPath string) []string {
	required := []string{
		filepath.Join(planningPath, "overview.md"),
		filepath.Join(planningPath, "plan.yaml"),
	}
	switch phase {
	case PhaseImplement:
		required = append(required, filepath.Join(planningPath, "execution.md"))
	case PhaseReview:
		// Review always requires execution.md because review only runs after implement completes.
		required = append(required,
			filepath.Join(planningPath, "execution.md"),
			filepath.Join(planningPath, "review.md"),
		)
	}
	return required
}

// CheckBoundary enforces the mechanical worktree contract for a phase.
func CheckBoundary(ctx context.Context, phase Phase, worktreePath string, requiredArtifacts []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	missing, err := missingArtifacts(requiredArtifacts)
	if err != nil {
		return err
	}
	dirty, err := dirtyPaths(ctx, worktreePath)
	if err != nil {
		return err
	}
	if len(missing) == 0 && len(dirty) == 0 {
		return nil
	}
	return &BoundaryError{
		Phase:            phase,
		MissingArtifacts: missing,
		DirtyPaths:       dirty,
	}
}

func missingArtifacts(requiredArtifacts []string) ([]string, error) {
	var missing []string
	for _, artifact := range requiredArtifacts {
		artifact = filepath.Clean(strings.TrimSpace(artifact))
		if artifact == "." || artifact == "" {
			continue
		}
		if _, err := os.Stat(artifact); err != nil {
			if os.IsNotExist(err) {
				missing = append(missing, artifact)
				continue
			}
			return nil, fmt.Errorf("stat required artifact %s: %w", artifact, err)
		}
	}
	return missing, nil
}

func dirtyPaths(ctx context.Context, worktreePath string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", worktreePath, "status", "--porcelain=v1", "--untracked-files=all")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.Env = gitCommandEnv(ctx)
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			return nil, fmt.Errorf("git status: %w", err)
		}
		return nil, fmt.Errorf("git status: %w: %s", err, msg)
	}

	return porcelainPaths(stdout.String()), nil
}

// porcelainPaths parses `git status --porcelain=v1` output into paths,
// skipping empty lines and anything under .steiner/. Lines are never
// left-trimmed because the leading column of the XY status may be a space.
func porcelainPaths(out string) []string {
	lines := strings.Split(strings.TrimRight(out, "\r\n"), "\n")
	paths := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		path := porcelainPath(line)
		if path == "" || strings.HasPrefix(path, ".steiner/") || path == ".steiner" {
			continue
		}
		paths = append(paths, path)
	}
	return paths
}

func porcelainPath(line string) string {
	if len(line) <= 3 {
		return ""
	}
	payload := strings.TrimSpace(line[3:])
	if payload == "" {
		return ""
	}
	if idx := strings.Index(payload, " -> "); idx >= 0 {
		return strings.TrimSpace(payload[idx+4:])
	}
	return payload
}
