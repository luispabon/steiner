package filesearch

import (
	"context"
	"fmt"
	"testing"
)

const (
	benchLimit = 500
	// benchTypingQuery is typed one rune at a time, so every keystroke can
	// reuse the previous one's match set through the query cache.
	benchTypingQuery = "internal/tui/model_"
)

var (
	benchSizes   = []int{100_000, 500_000}
	benchQueries = []struct {
		name  string
		query string
	}{
		{"1rune", "m"},
		{"3rune", "mod"},
		{"6rune", "model_"},
	}
)

func benchItems(b *testing.B, size int) []Item {
	b.Helper()
	return makeItems(syntheticPaths(size))
}

func BenchmarkSearchCold(b *testing.B) {
	for _, size := range benchSizes {
		items := benchItems(b, size)
		for _, q := range benchQueries {
			b.Run(fmt.Sprintf("%dk/%s", size/1000, q.name), func(b *testing.B) {
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					searcher := NewSearcher()
					if _, err := searcher.Search(context.Background(), Request{Items: items, Gen: 1, Query: q.query, Limit: benchLimit}); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkSearchTyping(b *testing.B) {
	typed := []rune(benchTypingQuery)
	for _, size := range benchSizes {
		items := benchItems(b, size)
		b.Run(fmt.Sprintf("%dk/typing", size/1000), func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				searcher := NewSearcher()
				for n := 1; n <= len(typed); n++ {
					if _, err := searcher.Search(context.Background(), Request{Items: items, Gen: 1, Query: string(typed[:n]), Limit: benchLimit}); err != nil {
						b.Fatal(err)
					}
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(typed)), "ns/keystroke")
		})
	}
}

func BenchmarkSearchBackspace(b *testing.B) {
	typed := []rune(benchTypingQuery)
	backspaced := string(typed[:len(typed)-1])
	for _, size := range benchSizes {
		items := benchItems(b, size)
		b.Run(fmt.Sprintf("%dk/backspace", size/1000), func(b *testing.B) {
			searcher := NewSearcher()
			for n := 1; n <= len(typed); n++ {
				if _, err := searcher.Search(context.Background(), Request{Items: items, Gen: 1, Query: string(typed[:n]), Limit: benchLimit}); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				if _, err := searcher.Search(context.Background(), Request{Items: items, Gen: 1, Query: backspaced, Limit: benchLimit}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
