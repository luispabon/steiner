package oneshot

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

type hostGitEnvKey struct{}

// WithHostGitEnv binds the complete host Git environment for oneshot helpers.
func WithHostGitEnv(ctx context.Context, env []string) context.Context {
	return context.WithValue(ctx, hostGitEnvKey{}, env)
}

func hostGitEnv(ctx context.Context) []string {
	if ctx == nil {
		return nil
	}
	env, _ := ctx.Value(hostGitEnvKey{}).([]string)
	return env
}

// HostGitEnv returns base with Git hooks and fsmonitor disabled and, when
// nonempty, GIT_COMMON_DIR pinned to commonDir.
func HostGitEnv(commonDir string, base []string) []string {
	values := make(map[string]string, len(base)+5)
	order := make([]string, 0, len(base)+5)
	for _, entry := range base {
		key, value, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		if _, exists := values[key]; !exists {
			order = append(order, key)
		}
		values[key] = value
	}

	count, err := strconv.ParseUint(values["GIT_CONFIG_COUNT"], 10, strconv.IntSize)
	// Malformed or unappendable counts are treated as zero so hardening remains
	// deterministic; a syntactically valid count is preserved only if two indexes fit.
	if err != nil || count > uint64(^uint(0)>>1)-2 {
		count = 0
	}
	for _, item := range []struct{ key, value string }{
		{"core.hooksPath", os.DevNull},
		{"core.fsmonitor", "false"},
	} {
		for _, key := range []string{fmt.Sprintf("GIT_CONFIG_KEY_%d", count), fmt.Sprintf("GIT_CONFIG_VALUE_%d", count)} {
			if !containsEnvKey(order, key) {
				order = append(order, key)
			}
		}
		values[fmt.Sprintf("GIT_CONFIG_KEY_%d", count)] = item.key
		values[fmt.Sprintf("GIT_CONFIG_VALUE_%d", count)] = item.value
		count++
	}
	values["GIT_CONFIG_COUNT"] = fmt.Sprint(count)
	if !containsEnvKey(order, "GIT_CONFIG_COUNT") {
		order = append(order, "GIT_CONFIG_COUNT")
	}
	if commonDir != "" {
		values["GIT_COMMON_DIR"] = commonDir
		if !containsEnvKey(order, "GIT_COMMON_DIR") {
			order = append(order, "GIT_COMMON_DIR")
		}
	} else {
		delete(values, "GIT_COMMON_DIR")
	}
	result := make([]string, 0, len(order))
	for _, key := range order {
		if value, ok := values[key]; ok {
			result = append(result, key+"="+value)
		}
	}
	return result
}

func containsEnvKey(keys []string, want string) bool {
	for _, key := range keys {
		if key == want {
			return true
		}
	}
	return false
}

func commandEnv(ctx context.Context) []string {
	if env := hostGitEnv(ctx); env != nil {
		return env
	}
	return os.Environ()
}

func gitCommandEnv(ctx context.Context) []string {
	if env := hostGitEnv(ctx); env != nil {
		return env
	}
	return os.Environ()
}

// sameGitDir reports whether a and b name the same directory. Git spells an
// absolute path from different working directories inconsistently (case, 8.3
// short names, symlinked parents), so callers compare identity, not bytes. A
// stat failure returns false, which leaves callers failing closed.
func sameGitDir(a, b string) bool {
	if a == b {
		return true
	}
	aInfo, err := os.Stat(a)
	if err != nil {
		return false
	}
	bInfo, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(aInfo, bInfo)
}

// ResolveCommonDir resolves the repository's common Git directory without
// honoring an inherited GIT_COMMON_DIR pin.
func ResolveCommonDir(ctx context.Context, root string) (string, error) {
	env := HostGitEnv("", commandEnvWithoutCommonDir(ctx))
	out, err := runGitOutputEnv(ctx, env, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", fmt.Errorf("resolve git common dir: %w", err)
	}
	return strings.TrimSpace(out), nil
}

// ResolveWorktreeGitDirs discovers a worktree's actual Git and common
// directories without honoring an inherited GIT_COMMON_DIR pin.
func ResolveWorktreeGitDirs(ctx context.Context, worktree string) (gitDir, commonDir string, err error) {
	env := HostGitEnv("", commandEnvWithoutCommonDir(ctx))
	gitDir, err = runGitOutputEnv(ctx, env, worktree, "rev-parse", "--path-format=absolute", "--git-dir")
	if err != nil {
		return "", "", fmt.Errorf("resolve worktree git dir: %w", err)
	}
	commonDir, err = runGitOutputEnv(ctx, env, worktree, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return "", "", fmt.Errorf("resolve worktree common dir: %w", err)
	}
	return strings.TrimSpace(gitDir), strings.TrimSpace(commonDir), nil
}

func commandEnvWithoutCommonDir(ctx context.Context) []string {
	base := commandEnv(ctx)
	result := make([]string, 0, len(base))
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || (key != "GIT_COMMON_DIR" && key != "GIT_DIR") {
			result = append(result, entry)
		}
	}
	return result
}

func runGitOutputEnv(ctx context.Context, env []string, workDir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", workDir}, args...)...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
