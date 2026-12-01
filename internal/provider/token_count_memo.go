package provider

import (
	"strings"
	"sync"
)

const (
	tokenCountMemoMaxEntries  = 4096
	tokenCountMemoMaxKeyBytes = 16 << 20
	tokenCountMemoMaxTextSize = 64 << 10
)

// Compaction repeatedly counts identical text, so each cached tokenizer shares these results.
var tokenizerCountMemos sync.Map

type tokenCountMemo struct {
	counter  textCounter
	mu       sync.Mutex
	counts   map[string]int
	keyBytes int
}

func memoizedTokenizerCounter(key string, counter textCounter) textCounter {
	if cached, ok := tokenizerCountMemos.Load(key); ok {
		return cached.(*tokenCountMemo)
	}
	memo := &tokenCountMemo{counter: counter, counts: make(map[string]int)}
	cached, _ := tokenizerCountMemos.LoadOrStore(key, memo)
	return cached.(*tokenCountMemo)
}

func (m *tokenCountMemo) Count(text string) (int, error) {
	if len(text) > tokenCountMemoMaxTextSize {
		return m.counter.Count(text)
	}
	m.mu.Lock()
	count, ok := m.counts[text]
	m.mu.Unlock()
	if ok {
		return count, nil
	}
	count, err := m.counter.Count(text)
	if err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.counts[text]; ok {
		return m.counts[text], nil
	}
	if len(m.counts)+1 > tokenCountMemoMaxEntries || m.keyBytes+len(text) > tokenCountMemoMaxKeyBytes {
		clear(m.counts)
		m.keyBytes = 0
	}
	key := strings.Clone(text)
	m.counts[key] = count
	m.keyBytes += len(key)
	return count, nil
}
