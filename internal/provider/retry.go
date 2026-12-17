package provider

import (
	"context"
	"errors"
	"fmt"
	"time"
)

type retryDecision struct {
	retry      bool
	reason     string
	retryAfter time.Duration
}

type retryAttemptInfo struct {
	Attempt       int
	MaxAttempts   int
	Delay         time.Duration
	Reason        string
	PartialStream bool
}

// classifyStreamRetryError suppresses retries for a provider timeout that matches
// context.DeadlineExceeded or a closed connection, when the call context is still
// live and the current attempt already delivered visible output. Retrying would
// make the TUI show abandoned text before the reset. Every other case, including
// any error before visible output, is handed to classify unchanged.
func classifyStreamRetryError(ctx context.Context, partial bool, err error, classify func(error) retryDecision) retryDecision {
	if partial && ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || isClosedConnectionError(err)) {
		return retryDecision{}
	}
	return classify(err)
}

func (c *Client) withRetry(
	ctx context.Context,
	operation func(attempt int) (bool, error),
	classify func(error) retryDecision,
	onRetry func(retryAttemptInfo),
) error {
	if c == nil {
		return errProviderNotInitialized
	}
	maxAttempts := c.retryAttempts()
	if maxAttempts < 1 {
		maxAttempts = 1
	}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		partialStream, err := operation(attempt)
		if err == nil {
			return nil
		}
		err = wrapUsageLimit(c.providerType, err, usageLimitNow())

		decision := classify(err)
		if !decision.retry || attempt == maxAttempts {
			return err
		}

		// A cancelled or expired call context must not produce retry side
		// effects (diagnostic events, stream resets, or a new attempt).
		if err := ctx.Err(); err != nil {
			return err
		}

		info := retryAttemptInfo{
			Attempt:       attempt + 1,
			MaxAttempts:   maxAttempts,
			Reason:        decision.reason,
			PartialStream: partialStream,
		}
		if decision.retryAfter > 0 {
			info.Delay = decision.retryAfter
		} else {
			info.Delay = c.retryBackoffDelay(attempt)
		}

		if onRetry != nil {
			onRetry(info)
		}
		if err := c.sleepForRetry(ctx, info.Delay); err != nil {
			return err
		}
	}

	return fmt.Errorf("retry loop exhausted")
}

func (c *Client) retryAttempts() int {
	if c == nil || !c.retry.Enabled || c.retry.MaxAttempts <= 1 {
		return 1
	}
	return c.retry.MaxAttempts
}

func (c *Client) retryBackoffDelay(attempt int) time.Duration {
	if c == nil || c.retry.InitialBackoff <= 0 {
		return 0
	}
	backoffCap := c.retry.InitialBackoff
	for i := 1; i < attempt; i++ {
		if c.retry.MaxBackoff > 0 && backoffCap >= c.retry.MaxBackoff {
			backoffCap = c.retry.MaxBackoff
			break
		}
		if backoffCap > time.Duration(1<<62) {
			break
		}
		backoffCap *= 2
	}
	if c.retry.MaxBackoff > 0 && backoffCap > c.retry.MaxBackoff {
		backoffCap = c.retry.MaxBackoff
	}
	if backoffCap <= 0 {
		return 0
	}
	if c.jitter != nil {
		return c.jitter(backoffCap)
	}
	return c.fullJitter(backoffCap)
}

func (c *Client) sleepForRetry(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		return nil
	}
	if c != nil && c.sleep != nil {
		return c.sleep(ctx, delay)
	}
	return defaultRetrySleep(ctx, delay)
}

func asHTTPError(err error) *HTTPError {
	if err == nil {
		return nil
	}
	var httpErr *HTTPError
	if errors.As(err, &httpErr) {
		return httpErr
	}
	return nil
}
