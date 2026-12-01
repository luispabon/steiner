package provider

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type memoTestCounter struct {
	calls atomic.Int64
	count func(string) (int, error)
}

func (c *memoTestCounter) Count(text string) (int, error) {
	c.calls.Add(1)
	return c.count(text)
}

func TestSelectTextCounterSharesMemoForEncoding(t *testing.T) {
	first, _, err := selectProductionTextCounter("gpt-4o")
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := selectProductionTextCounter("gpt-5")
	if err != nil {
		t.Fatal(err)
	}
	firstMemo, ok := first.(*tokenCountMemo)
	if !ok {
		t.Fatalf("first counter type = %T, want *tokenCountMemo", first)
	}
	secondMemo, ok := second.(*tokenCountMemo)
	if !ok || firstMemo != secondMemo {
		t.Fatalf("same encoding counters do not share memo: %p and %p", firstMemo, secondMemo)
	}
	text := fmt.Sprintf("shared memo text %p", firstMemo)
	if _, err := first.Count(text); err != nil {
		t.Fatal(err)
	}
	firstMemo.mu.Lock()
	_, cached := firstMemo.counts[text]
	firstMemo.mu.Unlock()
	if !cached {
		t.Fatal("first counter did not cache text")
	}
	if _, err := second.Count(text); err != nil {
		t.Fatal(err)
	}
	firstMemo.mu.Lock()
	defer firstMemo.mu.Unlock()
	if len(firstMemo.counts) != 1 {
		t.Fatalf("shared memo entries = %d, want 1", len(firstMemo.counts))
	}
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
		if _, ok := memo.counts["existing"]; ok {
			t.Fatal("existing key was not evicted")
		}
		if _, ok := memo.counts["new"]; !ok {
			t.Fatal("new key was not cached")
		}
		if memo.keyBytes != len("new") {
			t.Fatalf("keyBytes = %d, want %d", memo.keyBytes, len("new"))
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

	t.Run("exact size boundary is cached", func(t *testing.T) {
		counter := &memoTestCounter{count: func(text string) (int, error) { return len(text), nil }}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		text := string(make([]byte, tokenCountMemoMaxTextSize))
		for range 2 {
			if _, err := memo.Count(text); err != nil {
				t.Fatal(err)
			}
		}
		if got := counter.calls.Load(); got != 1 {
			t.Fatalf("underlying calls = %d, want 1", got)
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

	t.Run("concurrent misses", func(t *testing.T) {
		const workers = 100
		counter := &memoTestCounter{count: func(text string) (int, error) { return len(text), nil }}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		var wg sync.WaitGroup
		for i := range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				text := fmt.Sprintf("distinct-%03d", i)
				got, err := memo.Count(text)
				if err != nil || got != len(text) {
					t.Errorf("Count(%q) = %d, %v", text, got, err)
				}
			}()
		}
		wg.Wait()
		if len(memo.counts) != workers || memo.keyBytes != workers*len("distinct-000") {
			t.Fatalf("entries = %d, keyBytes = %d, want %d and %d", len(memo.counts), memo.keyBytes, workers, workers*len("distinct-000"))
		}
	})

	t.Run("tokenization does not hold memo lock", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		secondDone := make(chan struct{})
		counter := &memoTestCounter{count: func(text string) (int, error) {
			if text == "first" {
				close(started)
				<-release
			}
			return len(text), nil
		}}
		memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
		firstDone := make(chan struct{})
		go func() {
			defer close(firstDone)
			if _, err := memo.Count("first"); err != nil {
				t.Error(err)
			}
		}()
		<-started
		go func() {
			if _, err := memo.Count("second"); err != nil {
				t.Error(err)
			}
			close(secondDone)
		}()
		select {
		case <-secondDone:
		case <-time.After(time.Second):
			t.Fatal("second Count blocked during tokenization")
		}
		close(release)
		<-firstDone
	})
}
