package provider

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
)

type memoTestCounter struct {
	calls atomic.Int64
	count func(string) (int, error)
}

func (c *memoTestCounter) Count(text string) (int, error) {
	c.calls.Add(1)
	return c.count(text)
}

func TestTokenCountMemo(t *testing.T) {
	t.Run("hit", func(t *testing.T) {
		counter := &memoTestCounter{count: func(text string) (int, error) { return len(text), nil }}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		for range 2 {
			got, err := memo.Count("same")
			if err != nil || got != 4 {
				t.Fatalf("Count() = %d, %v, want 4, nil", got, err)
			}
		}
		if got := counter.calls.Load(); got != 1 {
			t.Fatalf("underlying calls = %d, want 1", got)
		}
	})

	t.Run("entry bound clears", func(t *testing.T) {
		counter := &memoTestCounter{count: func(string) (int, error) { return 1, nil }}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		for i := 0; i <= tokenCountMemoMaxEntries; i++ {
			if _, err := memo.Count(fmt.Sprintf("key-%d", i)); err != nil {
				t.Fatal(err)
			}
		}
		if len(memo.counts) != 1 {
			t.Fatalf("entries after overflow = %d, want 1", len(memo.counts))
		}
	})

	t.Run("byte bound clears", func(t *testing.T) {
		counter := &memoTestCounter{count: func(string) (int, error) { return 1, nil }}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		memo.counts["existing"] = 1
		memo.keyBytes = tokenCountMemoMaxKeyBytes
		if _, err := memo.Count("new"); err != nil {
			t.Fatal(err)
		}
		if memo.keyBytes > tokenCountMemoMaxKeyBytes {
			t.Fatalf("retained key bytes = %d, exceeds bound", memo.keyBytes)
		}
		if len(memo.counts) == 0 {
			t.Fatal("expected last key to be cached")
		}
	})

	t.Run("oversized bypasses", func(t *testing.T) {
		counter := &memoTestCounter{count: func(text string) (int, error) { return len(text), nil }}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		text := string(make([]byte, tokenCountMemoMaxTextSize+1))
		for range 2 {
			if _, err := memo.Count(text); err != nil {
				t.Fatal(err)
			}
		}
		if got := counter.calls.Load(); got != 2 || len(memo.counts) != 0 {
			t.Fatalf("calls = %d, entries = %d, want 2 and 0", got, len(memo.counts))
		}
	})

	t.Run("errors are not cached", func(t *testing.T) {
		counter := &memoTestCounter{count: func(string) (int, error) { return 0, errors.New("count failed") }}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		for range 2 {
			if _, err := memo.Count("bad"); err == nil {
				t.Fatal("Count() error = nil, want error")
			}
		}
		if got := counter.calls.Load(); got != 2 {
			t.Fatalf("underlying calls = %d, want 2", got)
		}
	})

	t.Run("concurrent counts", func(t *testing.T) {
		counter := &memoTestCounter{count: func(text string) (int, error) { return len(text), nil }}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		var wg sync.WaitGroup
		for range 100 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for range 100 {
					got, err := memo.Count("shared text")
					if err != nil || got != len("shared text") {
						t.Errorf("Count() = %d, %v", got, err)
						return
					}
				}
			}()
		}
		wg.Wait()
	})
}
