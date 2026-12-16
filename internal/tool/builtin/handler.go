package builtin

import (
	"context"
	"fmt"
)

// typedHandlerOptions configures one typed built-in tool handler. prepare runs
// on the decoded input address before run, and its errors pass through as-is.
type typedHandlerOptions[T any] struct {
	name    string
	prepare func(*T) error
	run     func(context.Context, T) (any, error)
}

// typedHandler decodes loose model input into T, wraps decode failures with
// the tool name, optionally prepares the decoded value, then runs the handler.
func typedHandler[T any](opts typedHandlerOptions[T]) func(context.Context, map[string]any) (any, error) {
	return func(ctx context.Context, input map[string]any) (any, error) {
		in, err := decodeInput[T](input)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", opts.name, err)
		}
		if opts.prepare != nil {
			if err := opts.prepare(&in); err != nil {
				return nil, err
			}
		}
		return opts.run(ctx, in)
	}
}
