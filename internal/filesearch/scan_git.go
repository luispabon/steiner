package filesearch

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
)

// maxGitPathBytes bounds one path from git's NUL-separated output.
const maxGitPathBytes = 1 << 20

// scanGit streams git's view of the worktree into c and reports how many paths
// git listed. Deleted tracked files are read concurrently because that command
// stats the whole index; the collector emits them with the rest of the stream
// and the index drops them when the sorted snapshot is published.
func scanGit(ctx context.Context, c *pathCollector) (map[string]struct{}, int, error) {
	var wg sync.WaitGroup
	wg.Add(1)
	var deleted map[string]struct{}
	go func() {
		defer wg.Done()
		// A failed -d only means a stale tracked entry survives the snapshot until
		// its deletion is committed, which the picker already accepts.
		deleted, _ = gitDeleted(ctx, c.root)
	}()

	entries, err := gitFiles(ctx, c.root, c)
	wg.Wait()
	if err != nil {
		return nil, entries, err
	}
	// Gitignored .steiner content is still force-included by the picker, so walk
	// it directly; the collector's seen set skips entries git already listed. An
	// unreadable subtree only loses those entries.
	if entries > 0 {
		steinerRoot := filepath.Join(c.root, ".steiner")
		if info, statErr := os.Stat(steinerRoot); statErr == nil && info.IsDir() {
			_ = walkEntries(c, steinerRoot)
		}
	}
	return deleted, entries, nil
}

// gitFiles runs git ls-files from root. Because -C changes the directory before
// listing, paths are relative to root even when root is a repository
// subdirectory. Untracked directories are not listed, so an empty directory
// never appears in a git-backed index.
func gitFiles(ctx context.Context, root string, c *pathCollector) (int, error) {
	// No --deduplicate: it needs git 2.31, and on older git the command would
	// fail into the ignore-blind walker. The collector's seen set drops the
	// duplicate paths -c -o can list (an unmerged path appears in both).
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", root, "ls-files", "-z", "-c", "-o", "--exclude-standard")
	cmd.Env = gitEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return 0, fmt.Errorf("git ls-files stdout: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("start git ls-files: %w", err)
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 0, 64*1024), maxGitPathBytes)
	scanner.Split(splitNUL)
	count := 0
	for scanner.Scan() {
		rel := scanner.Text()
		if rel == "" {
			continue
		}
		count++
		c.add(rel, false)
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return count, ctxErr
	}
	if scanErr != nil {
		return count, fmt.Errorf("read git ls-files: %w", scanErr)
	}
	if waitErr != nil {
		return count, fmt.Errorf("git ls-files: %w: %s", waitErr, strings.TrimSpace(stderr.String()))
	}
	return count, nil
}

func gitDeleted(ctx context.Context, root string) (map[string]struct{}, error) {
	cmd := exec.CommandContext(ctx, "git", "--no-optional-locks", "-C", root, "ls-files", "-z", "-d")
	cmd.Env = gitEnv()
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files -d: %w", err)
	}
	deleted := make(map[string]struct{})
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel != "" {
			deleted[rel] = struct{}{}
		}
	}
	return deleted, nil
}

func gitEnv() []string {
	return append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
}

// splitNUL splits the NUL-terminated paths produced by git's -z output.
func splitNUL(data []byte, atEOF bool) (advance int, token []byte, tokenErr error) {
	if i := bytes.IndexByte(data, 0); i >= 0 {
		return i + 1, data[:i], nil
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}
