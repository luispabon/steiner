package provider

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"
)

// fakeTimeoutError implements net.Error with Timeout() true, the shape a
// dial or read deadline produces.
type fakeTimeoutError struct{}

func (fakeTimeoutError) Error() string   { return "fake: i/o timeout" }
func (fakeTimeoutError) Timeout() bool   { return true }
func (fakeTimeoutError) Temporary() bool { return true }

func TestClassifyErrorClass(t *testing.T) {
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	deadlineCtx, deadlineCancel := context.WithTimeout(context.Background(), 0)
	defer deadlineCancel()
	<-deadlineCtx.Done()

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want errorClass
	}{
		{
			name: "nil error",
			ctx:  context.Background(),
			err:  nil,
			want: "",
		},
		{
			name: "caller cancelled context",
			ctx:  cancelledCtx,
			err:  fmt.Errorf("read response: %w", context.Canceled),
			want: errorClassContextCancelled,
		},
		{
			name: "caller deadline exceeded",
			ctx:  deadlineCtx,
			err:  fmt.Errorf("read response: %w", context.DeadlineExceeded),
			want: errorClassContextCancelled,
		},
		{
			name: "decode chat completion response",
			ctx:  context.Background(),
			err:  errDecodeChatCompletionResponse,
			want: errorClassDecodeError,
		},
		{
			name: "decode stream chunk unexpected",
			ctx:  context.Background(),
			err:  errDecodeStreamChunkUnexpected,
			want: errorClassDecodeError,
		},
		{
			name: "claude subscription decode stream",
			ctx:  context.Background(),
			err:  fmt.Errorf("%w: duplicate message_start", errClaudeSubDecodeStream),
			want: errorClassDecodeError,
		},
		{
			name: "http 429 rate limited",
			ctx:  context.Background(),
			err:  &HTTPError{StatusCode: http.StatusTooManyRequests, Status: "429 Too Many Requests"},
			want: errorClassRateLimited,
		},
		{
			name: "http 500",
			ctx:  context.Background(),
			err:  &HTTPError{StatusCode: http.StatusInternalServerError, Status: "500"},
			want: errorClassHTTP5xx,
		},
		{
			name: "http 503",
			ctx:  context.Background(),
			err:  &HTTPError{StatusCode: http.StatusServiceUnavailable, Status: "503"},
			want: errorClassHTTP5xx,
		},
		{
			name: "http 404",
			ctx:  context.Background(),
			err:  &HTTPError{StatusCode: http.StatusNotFound, Status: "404"},
			want: errorClassHTTP4xx,
		},
		{
			name: "net.Error timeout without caller cancellation",
			ctx:  context.Background(),
			err:  fakeTimeoutError{},
			want: errorClassTimeout,
		},
		{
			name: "text timeout without caller cancellation",
			ctx:  context.Background(),
			err:  errors.New("dial tcp: i/o timeout"),
			want: errorClassTimeout,
		},
		{
			name: "connection reset by peer",
			ctx:  context.Background(),
			err:  &net.OpError{Op: "read", Err: errors.New("connection reset by peer")},
			want: errorClassConnectionReset,
		},
		{
			name: "unexpected eof",
			ctx:  context.Background(),
			err:  fmt.Errorf("read response: %w", fmt.Errorf("unexpected EOF")),
			want: errorClassConnectionReset,
		},
		{
			name: "broken pipe",
			ctx:  context.Background(),
			err:  errors.New("write tcp: broken pipe"),
			want: errorClassConnectionReset,
		},
		{
			name: "http2 stream error text",
			ctx:  context.Background(),
			err:  errors.New("http2: stream error: stream ID 1; INTERNAL_ERROR"),
			want: errorClassConnectionReset,
		},
		{
			name: "http/2 stream error text",
			ctx:  context.Background(),
			err:  errors.New("http/2 stream error: PROTOCOL_ERROR"),
			want: errorClassConnectionReset,
		},
		{
			name: "closed network connection sentinel",
			ctx:  context.Background(),
			err:  net.ErrClosed,
			want: errorClassConnectionReset,
		},
		{
			name: "wrapped closed network connection",
			ctx:  context.Background(),
			err:  fmt.Errorf("write request: %w", net.ErrClosed),
			want: errorClassConnectionReset,
		},
		{
			name: "closed network connection text",
			ctx:  context.Background(),
			err:  errors.New("write tcp: use of closed network connection"),
			want: errorClassConnectionReset,
		},
		{
			name: "closed network connection with cancelled call context",
			ctx:  cancelledCtx,
			err:  net.ErrClosed,
			want: errorClassContextCancelled,
		},
		{
			name: "uncategorized error",
			ctx:  context.Background(),
			err:  errors.New("something odd happened"),
			want: errorClassOther,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := classifyErrorClass(tt.ctx, tt.err)
			if got != tt.want {
				t.Errorf("classifyErrorClass() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestErrorClass(t *testing.T) {
	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{
			name: "nil error",
			ctx:  context.Background(),
			err:  nil,
			want: "",
		},
		{
			name: "http 429 rate limited",
			ctx:  context.Background(),
			err:  &HTTPError{StatusCode: http.StatusTooManyRequests, Status: "429 Too Many Requests"},
			want: "rate_limited",
		},
		{
			name: "http 503",
			ctx:  context.Background(),
			err:  &HTTPError{StatusCode: http.StatusServiceUnavailable, Status: "503"},
			want: "http_5xx",
		},
		{
			name: "http 400",
			ctx:  context.Background(),
			err:  &HTTPError{StatusCode: http.StatusBadRequest, Status: "400 Bad Request"},
			want: "http_4xx",
		},
		{
			name: "cancelled context",
			ctx:  cancelledCtx,
			err:  context.Canceled,
			want: "context_cancelled",
		},
		{
			name: "deadline exceeded",
			ctx:  context.Background(),
			err:  context.DeadlineExceeded,
			want: "timeout",
		},
		{
			name: "wrapped deadline exceeded",
			ctx:  context.Background(),
			err:  fmt.Errorf("read response: %w", context.DeadlineExceeded),
			want: "timeout",
		},
		{
			name: "plain error",
			ctx:  context.Background(),
			err:  errors.New("x"),
			want: "other",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ErrorClass(tt.ctx, tt.err); got != tt.want {
				t.Errorf("ErrorClass() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBoundedError(t *testing.T) {
	t.Run("nil error", func(t *testing.T) {
		if got := boundedError(nil); got != "" {
			t.Errorf("boundedError(nil) = %q, want empty", got)
		}
	})

	t.Run("short error passes through", func(t *testing.T) {
		err := errors.New("boom")
		if got := boundedError(err); got != "boom" {
			t.Errorf("boundedError() = %q, want %q", got, "boom")
		}
	})

	t.Run("long ASCII error is truncated", func(t *testing.T) {
		long := ""
		for i := 0; i < 500; i++ {
			long += "x"
		}
		got := boundedError(errors.New(long))
		if utf8.RuneCountInString(got) != maxErrorLength {
			t.Errorf("rune count of boundedError() = %d, want %d", utf8.RuneCountInString(got), maxErrorLength)
		}
	})

	t.Run("multi-byte UTF-8 error is truncated to rune limit", func(t *testing.T) {
		// Create an error with 300 multi-byte characters (日 is 3 bytes)
		long := strings.Repeat("日", 300)
		got := boundedError(errors.New(long))
		runeCnt := utf8.RuneCountInString(got)
		if runeCnt != maxErrorLength {
			t.Errorf("rune count of multi-byte error = %d, want %d", runeCnt, maxErrorLength)
		}
		// Verify output is valid UTF-8
		if !utf8.ValidString(got) {
			t.Errorf("boundedError produced invalid UTF-8")
		}
		// Verify we got the right prefix (first 200 日 characters)
		expected := strings.Repeat("日", maxErrorLength)
		if got != expected {
			t.Errorf("boundedError() = %q, want %q", got, expected)
		}
	})

	t.Run("mixed ASCII and multi-byte error is truncated correctly", func(t *testing.T) {
		// Create a mixed string: "Error: " + many 日
		mixed := "Error: " + strings.Repeat("日", 300)
		got := boundedError(errors.New(mixed))
		if utf8.RuneCountInString(got) != maxErrorLength {
			t.Errorf("rune count = %d, want %d", utf8.RuneCountInString(got), maxErrorLength)
		}
		if !utf8.ValidString(got) {
			t.Errorf("boundedError produced invalid UTF-8")
		}
	})
}

// timeoutSensitiveDialError exercises the net.OpError unwrap path with a
// wrapped timeout, mirroring a real dial timeout's shape.
func TestClassifyErrorClassNetOpErrorTimeout(t *testing.T) {
	err := &net.OpError{Op: "dial", Err: fakeTimeoutError{}}
	if got := classifyErrorClass(context.Background(), err); got != errorClassTimeout {
		t.Errorf("classifyErrorClass() = %q, want %q", got, errorClassTimeout)
	}
}
