package sandbox

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	// goFlagsEnvVar is the Go variable that carries default build flags.
	goFlagsEnvVar = "GOFLAGS"
	// goTrimpathFlag keeps the package directory out of Go build action IDs, so
	// every worktree shares one set of build cache entries.
	goTrimpathFlag = "-trimpath"
	// goFlagsLookupTimeout bounds the host `go env GOFLAGS` lookup.
	goFlagsLookupTimeout = 5 * time.Second
	// goFlagsWaitDelay bounds what an orphaned child of the lookup can add: a
	// descendant holding stdout would otherwise keep Output blocked past the
	// context deadline.
	goFlagsWaitDelay = time.Second
	// goFlagsProbeAttempts caps how often one Sandbox retries a failed lookup
	// before it sticks with the env fallback for the rest of the session.
	goFlagsProbeAttempts = 3
)

// goEnvGOFLAGS returns the host's effective GOFLAGS. Overriding the variable
// would drop a value written with `go env -w`, so the value comes from go.
func goEnvGOFLAGS(ctx context.Context, env []string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "env", goFlagsEnvVar)
	cmd.Env = env
	cmd.WaitDelay = goFlagsWaitDelay
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("go env %s: %w", goFlagsEnvVar, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// goWorktreeRoot is the directory below the project root that holds sub-agent
// and oneshot worktrees.
func goWorktreeRoot(root string) string {
	return filepath.Join(root, ".steiner", "worktrees")
}

// goTrimpathEnv returns env with -trimpath merged into GOFLAGS when the command
// works inside a worktree, sandbox.go_trimpath is on, and neither the caller's
// extra environment nor the effective GOFLAGS already carries the flag. foldCase
// selects Windows case-insensitive name handling. The flag keeps each
// worktree's path out of Go build action IDs, so all worktrees share one set of
// build cache entries.
func (s *Sandbox) goTrimpathEnv(env, extraEnv []string, cmdDir string, foldCase bool) []string {
	if !s.cfg.GoTrimpath || !s.goTrimpathApplies(cmdDir) {
		return env
	}
	if hasEnvName(extraEnv, goFlagsEnvVar, foldCase) {
		return env
	}
	base := s.effectiveGoFlags(env, foldCase)
	if goFlagsHasTrimpath(base) {
		return env
	}
	return setEnvName(env, goFlagsEnvVar, strings.TrimSpace(base+" "+goTrimpathFlag), foldCase)
}

// goTrimpathApplies reports whether a command running in cmdDir works inside a
// worktree. Delegated sub-agents reuse the parent's Sandbox, so the project
// root stays the main checkout and only the command directory and the sandbox
// work directory can name a worktree.
func (s *Sandbox) goTrimpathApplies(cmdDir string) bool {
	return s.inGoWorktree(cmdDir) || s.inGoWorktree(s.workDir)
}

// inGoWorktree reports whether dir is inside the project root's worktree
// directory. A relative dir resolves against the process directory, as os/exec
// does. Symlinks are resolved only when s.root is already canonical, so a
// command that names the root the way the session does still matches.
func (s *Sandbox) inGoWorktree(dir string) bool {
	if dir == "" || s.root == "" {
		return false
	}
	base := goWorktreeRoot(s.root)
	dir = absPath(dir)
	if s.rootCanonical() {
		base = resolvedPath(base)
		dir = resolvedPath(dir)
	}
	return pathWithin(base, dir)
}

// rootCanonical reports whether s.root is already its own symlink-resolved
// path.
func (s *Sandbox) rootCanonical() bool {
	resolved, err := filepath.EvalSymlinks(s.root)
	return err == nil && resolved == filepath.Clean(s.root)
}

// absPath returns dir cleaned and absolute.
func absPath(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return filepath.Clean(dir)
	}
	return abs
}

// resolvedPath returns path with symlinks resolved, or its cleaned absolute
// form when resolution fails.
func resolvedPath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return absPath(path)
	}
	return resolved
}

// effectiveGoFlags returns the GOFLAGS worktree builds start from: the value
// `go env GOFLAGS` reports for the probe environment. A successful lookup is
// kept for the rest of the session, so a mid-session `go env -w` reaches later
// sessions only. A failed lookup falls back to the env entry for that call and
// is retried, up to goFlagsProbeAttempts attempts per Sandbox.
func (s *Sandbox) effectiveGoFlags(env []string, foldCase bool) string {
	s.goFlagsMu.Lock()
	defer s.goFlagsMu.Unlock()
	if s.goFlagsKnown {
		return s.goFlagsValue
	}
	fallback := envValue(env, goFlagsEnvVar, foldCase)
	if s.goFlagsAttempts >= goFlagsProbeAttempts {
		return fallback
	}
	s.goFlagsAttempts++
	runner := s.goFlagsRunner
	if runner == nil {
		runner = goEnvGOFLAGS
	}
	// GOTOOLCHAIN=local keeps the probe from downloading a toolchain. The wrap
	// paths carry no context, so the lookup carries its own deadline: a hung go
	// command must not stall a tool call.
	ctx, cancel := context.WithTimeout(context.Background(), goFlagsLookupTimeout)
	defer cancel()
	value, err := runner(ctx, setEnvName(env, "GOTOOLCHAIN", "local", foldCase))
	if err != nil {
		return fallback
	}
	s.goFlagsValue = strings.TrimSpace(value)
	s.goFlagsKnown = true
	return s.goFlagsValue
}

// envValue returns the last value env sets for name.
func envValue(env []string, name string, foldCase bool) string {
	value := ""
	for _, kv := range env {
		key, got, ok := strings.Cut(kv, "=")
		if ok && (key == name || (foldCase && strings.EqualFold(key, name))) {
			value = got
		}
	}
	return value
}

// goFlagsHasTrimpath reports whether whitespace-separated flags already carry
// any -trimpath token. Every explicit form counts, -trimpath=false included,
// so a user who turned the flag off keeps it off instead of getting it back.
func goFlagsHasTrimpath(flags string) bool {
	for _, token := range strings.Fields(flags) {
		if token == goTrimpathFlag || strings.HasPrefix(token, goTrimpathFlag+"=") {
			return true
		}
	}
	return false
}
