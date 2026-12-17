package builtin

import (
	"context"
	"errors"
	"testing"
)

type handlerTestInput struct {
	Value string `json:"value"`
}

func TestTypedHandlerWrapsDecodeError(t *testing.T) {
	raw := map[string]any{"value": "ok", "unknown": true}
	_, decodeErr := decodeInput[handlerTestInput](raw)
	if decodeErr == nil {
		t.Fatal("decodeInput error = nil, want unknown field error")
	}

	runCalled := false
	handler := typedHandler(typedHandlerOptions[handlerTestInput]{
		name: "test_tool",
		run: func(context.Context, handlerTestInput) (any, error) {
			runCalled = true
			return nil, nil
		},
	})

	_, err := handler(context.Background(), raw)
	if err == nil {
		t.Fatal("typedHandler error = nil, want decode error")
	}
	if got, want := err.Error(), "test_tool: "+decodeErr.Error(); got != want {
		t.Fatalf("typedHandler error = %q, want %q", got, want)
	}
	if unwrapped := errors.Unwrap(err); unwrapped == nil || unwrapped.Error() != decodeErr.Error() {
		t.Fatalf("unwrapped error = %v, want original error %v", unwrapped, decodeErr)
	}
	if runCalled {
		t.Fatal("run called after decode error")
	}
}

func TestTypedHandlerPrepareInvocationAndErrorPassThrough(t *testing.T) {
	t.Run("mutates decoded value before run", func(t *testing.T) {
		var got handlerTestInput
		handler := typedHandler(typedHandlerOptions[handlerTestInput]{
			name: "test_tool",
			prepare: func(in *handlerTestInput) error {
				in.Value += "-prepared"
				return nil
			},
			run: func(_ context.Context, in handlerTestInput) (any, error) {
				got = in
				return in.Value, nil
			},
		})

		result, err := handler(context.Background(), map[string]any{"value": "decoded"})
		if err != nil {
			t.Fatalf("typedHandler error = %v", err)
		}
		if got.Value != "decoded-prepared" {
			t.Fatalf("run input value = %q, want decoded-prepared", got.Value)
		}
		if result != "decoded-prepared" {
			t.Fatalf("result = %v, want decoded-prepared", result)
		}
	})

	t.Run("returns prepare error unwrapped", func(t *testing.T) {
		prepareErr := errors.New("prepare failed")
		runCalled := false
		handler := typedHandler(typedHandlerOptions[handlerTestInput]{
			name: "test_tool",
			prepare: func(*handlerTestInput) error {
				return prepareErr
			},
			run: func(context.Context, handlerTestInput) (any, error) {
				runCalled = true
				return nil, nil
			},
		})

		_, err := handler(context.Background(), map[string]any{"value": "decoded"})
		if !errors.Is(err, prepareErr) || errors.Unwrap(err) != nil {
			t.Fatalf("typedHandler error = %v, want unwrapped prepare error %v", err, prepareErr)
		}
		if runCalled {
			t.Fatal("run called after prepare error")
		}
	})
}

func TestTypedHandlerRunInvocation(t *testing.T) {
	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "marker")

	var gotCtx context.Context
	var got handlerTestInput
	handler := typedHandler(typedHandlerOptions[handlerTestInput]{
		name: "test_tool",
		run: func(ctx context.Context, in handlerTestInput) (any, error) {
			gotCtx = ctx
			got = in
			return in.Value, nil
		},
	})

	result, err := handler(ctx, map[string]any{"value": "decoded"})
	if err != nil {
		t.Fatalf("typedHandler error = %v", err)
	}
	if gotCtx != ctx {
		t.Fatal("run context differs from handler context")
	}
	if got.Value != "decoded" {
		t.Fatalf("run input value = %q, want decoded", got.Value)
	}
	if result != "decoded" {
		t.Fatalf("result = %v, want decoded", result)
	}
}

func TestTypedHandlerNilInput(t *testing.T) {
	prepareCalled := false
	var got handlerTestInput
	handler := typedHandler(typedHandlerOptions[handlerTestInput]{
		name: "test_tool",
		prepare: func(in *handlerTestInput) error {
			prepareCalled = true
			if *in != (handlerTestInput{}) {
				t.Fatalf("prepare input = %+v, want zero value", *in)
			}
			return nil
		},
		run: func(_ context.Context, in handlerTestInput) (any, error) {
			got = in
			return "ok", nil
		},
	})

	result, err := handler(context.Background(), nil)
	if err != nil {
		t.Fatalf("typedHandler error = %v", err)
	}
	if !prepareCalled {
		t.Fatal("prepare not called for nil input")
	}
	if got != (handlerTestInput{}) {
		t.Fatalf("run input = %+v, want zero value", got)
	}
	if result != "ok" {
		t.Fatalf("result = %v, want ok", result)
	}
}
