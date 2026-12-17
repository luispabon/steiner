package acp

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// canonicalPathOptions names the path being validated in error messages. A
// blank path reports emptyMessage when set, and prefix is prepended to every
// message.
type canonicalPathOptions struct {
	prefix       string
	label        string
	emptyMessage string
}

// canonicalExistingAbsDirs validates that every path is an absolute existing
// directory, canonicalizes symlinks, deduplicates, and preserves input order.
func canonicalExistingAbsDirs(raw []string, opts canonicalPathOptions) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, path := range raw {
		blank := strings.TrimSpace(path) == ""
		if blank && opts.emptyMessage != "" {
			return nil, errors.New(opts.prefix + opts.emptyMessage)
		}
		if blank || !filepath.IsAbs(path) {
			return nil, fmt.Errorf("%s%s %q must be an absolute path", opts.prefix, opts.label, path)
		}
		resolved, err := filepath.EvalSymlinks(filepath.Clean(path))
		if err != nil {
			return nil, fmt.Errorf("%sresolve %s %q: %w", opts.prefix, opts.label, path, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, fmt.Errorf("%sstat %s %q: %w", opts.prefix, opts.label, path, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("%s%s %q is not a directory", opts.prefix, opts.label, path)
		}
		canonical := filepath.Clean(resolved)
		if _, ok := seen[canonical]; ok {
			continue
		}
		seen[canonical] = struct{}{}
		out = append(out, canonical)
	}
	return out, nil
}
