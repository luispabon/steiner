package builtin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/luispabon/steiner/internal/tool"
)

// NewGrepTool creates a ToolDef for the grep tool.
func NewGrepTool(env Env) tool.ToolDef {
	return tool.ToolDef{
		Name:            "grep",
		ParallelSafe:    true,
		Description:     `Search file contents with paginated logical results. Use output_mode="files_with_matches" to locate relevant files, output_mode="count" for per-file counts, and output_mode="content" with context to inspect matches.`,
		ParameterSchema: GrepSchema(),
		Handler: typedHandler(typedHandlerOptions[GrepInput]{
			name: "grep",
			run: func(ctx context.Context, in GrepInput) (any, error) {
				normalizeGrep(&in)
				if err := validateGrep(&in); err != nil {
					return nil, fmt.Errorf("grep: %w", err)
				}

				if in.OutputMode == "" {
					in.OutputMode = "content"
				}
				if in.LineNumbers == nil {
					v := true
					in.LineNumbers = &v
				}
				if in.Context > 0 {
					if in.BeforeContext == 0 {
						in.BeforeContext = in.Context
					}
					if in.AfterContext == 0 {
						in.AfterContext = in.Context
					}
				}

				validModes := map[string]bool{
					"content":            true,
					"files_with_matches": true,
					"count":              true,
				}
				if !validModes[in.OutputMode] {
					return nil, fmt.Errorf("grep: invalid output_mode: %q", in.OutputMode)
				}

				searchPath := in.Path
				if searchPath == "" {
					searchPath = "."
				}
				policy := env.PathPolicy.WithVirtualTmpRequest(searchPath)
				absPath, err := policy.ResolveReadPath(searchPath)
				if err != nil {
					return nil, fmt.Errorf("grep: %w", err)
				}

				showLines := true
				if in.LineNumbers != nil {
					showLines = *in.LineNumbers
				}

				searchCtx, cancel := grepContext(ctx, env.GrepTimeout)
				defer cancel()

				files, stats, err := grepSearch(searchCtx, grepSearchParams{
					root:        absPath,
					displayPath: searchPath,
					pattern:     in.Pattern,
					caseInsens:  in.CaseInsensitive,
					multiline:   in.Multiline,
					fileGlob:    in.Glob,
					fileType:    in.Type,
					excluder:    env.Excluder,
					policy:      &policy,
					window:      &grepPageWindow{mode: in.OutputMode, offset: in.Offset, headLimit: in.HeadLimit},
				})
				if err != nil {
					return nil, fmt.Errorf("grep: %w", grepSearchError(searchCtx, err))
				}

				result := buildGrepResult(files, stats, in.OutputMode, showLines, in.BeforeContext, in.AfterContext, in.Offset, in.HeadLimit)
				return result, nil
			},
		}),
	}
}

// errGrepTimeout marks a search canceled because limits.tool_timeouts["grep"]
// expired, so the handler can attribute the failure to that setting.
var errGrepTimeout = errors.New(`limits.tool_timeouts["grep"] expired`)

// grepContext applies the configured grep deadline to ctx. A non-positive
// timeout leaves ctx untouched; a positive one can only tighten an earlier
// caller deadline. The deadline is cooperative: it is checked during traversal
// and before each file is scanned, so a long regex match on one file can
// overrun it.
func grepContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeoutCause(ctx, timeout, fmt.Errorf("%w after %s", errGrepTimeout, timeout))
}

// grepSearchError labels a search failure that the configured grep deadline
// caused. Caller cancellation and caller deadlines keep their own cause and
// pass through unchanged. The returned error wraps err so errors.Is keeps
// working.
func grepSearchError(searchCtx context.Context, err error) error {
	cause := context.Cause(searchCtx)
	if !errors.Is(cause, errGrepTimeout) {
		return err
	}
	return fmt.Errorf("%w: %w", err, cause)
}
