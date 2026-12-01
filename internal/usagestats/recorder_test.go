package usagestats

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

var (
	baseTime  = time.Date(2024, 1, 15, 10, 30, 0, 0, time.UTC)
	hourStart = time.Date(2024, 1, 15, 10, 0, 0, 0, time.UTC)
	nextHour  = time.Date(2024, 1, 15, 11, 0, 0, 0, time.UTC)
	prevHour  = time.Date(2024, 1, 15, 9, 0, 0, 0, time.UTC)
)

func isolateTest(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
}

func fixedClock(t time.Time) func() time.Time {
	return func() time.Time { return t }
}

// newTestRecorder returns a Recorder whose writer is drained and stopped before
// the test's cleanup removes its temp dirs, so a background store write cannot
// outlive the filesystem it writes to.
func newTestRecorder(t *testing.T, now func() time.Time) *Recorder {
	t.Helper()
	rec := New(now)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// errRetryDropped is asserted by tests that expect a dropped batch.
		if err := rec.Drain(ctx); err != nil && !errors.Is(err, errRetryDropped) {
			t.Errorf("drain usage stats recorder: %v", err)
		}
		rec.Close()
	})
	return rec
}

func TestNew_nilClockDefaultsToTimeNow(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, nil)
	if r == nil {
		t.Fatal("expected non-nil recorder")
	}
	got := r.now()
	if got.IsZero() {
		t.Error("expected non-zero time from default clock")
	}
}

func TestRecorderResetSession(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{
		ProviderAlias:   "p",
		ProviderType:    "openai",
		BackendModelID:  "m",
		PromptTokens:    100,
		CacheReadTokens: 50,
		Source:          SourceParent,
		At:              baseTime,
	})

	before := r.Window(time.Hour)
	if len(before.Rows) != 1 {
		t.Fatalf("Window rows before reset: got %d, want 1", len(before.Rows))
	}
	if rate, ok := r.SessionReportFor(SourceParent).HitRate(); !ok || rate != 0.5 {
		t.Fatalf("parent HitRate before reset = %v, %v; want 0.5, true", rate, ok)
	}

	r.ResetSession()

	parent := r.SessionReportFor(SourceParent)
	if rate, ok := parent.HitRate(); ok || rate != 0 {
		t.Fatalf("parent HitRate after reset = %v, %v; want 0, false", rate, ok)
	}
	if rate, ok := parent.LastHitRate(); ok || rate != 0 {
		t.Fatalf("parent LastHitRate after reset = %v, %v; want 0, false", rate, ok)
	}
	if got := r.SessionReport(); got != (SessionReport{}) {
		t.Fatalf("blended session report after reset = %+v, want zero", got)
	}

	after := r.Window(time.Hour)
	if len(after.Rows) != 1 || !reflect.DeepEqual(after.Rows[0], before.Rows[0]) {
		t.Fatalf("Window after reset = %+v, want persisted row %+v", after.Rows, before.Rows)
	}
}

func TestRecord_bucketing(t *testing.T) {
	tests := []struct {
		name         string
		observations []Observation
		wantBuckets  int
	}{
		{
			name: "same hour and key merges",
			observations: []Observation{
				{ProviderAlias: "a", ProviderType: "openai", BackendModelID: "gpt-4", PromptTokens: 100, CompletionTokens: 20, At: baseTime},
				{ProviderAlias: "a", ProviderType: "openai", BackendModelID: "gpt-4", PromptTokens: 50, CompletionTokens: 10, At: baseTime.Add(15 * time.Minute)},
			},
			wantBuckets: 1,
		},
		{
			name: "different key splits",
			observations: []Observation{
				{ProviderAlias: "a", ProviderType: "openai", BackendModelID: "gpt-4", PromptTokens: 100, At: baseTime},
				{ProviderAlias: "b", ProviderType: "openai", BackendModelID: "gpt-4", PromptTokens: 100, At: baseTime},
			},
			wantBuckets: 2,
		},
		{
			name: "different hour splits",
			observations: []Observation{
				{ProviderAlias: "a", ProviderType: "openai", BackendModelID: "gpt-4", PromptTokens: 100, At: baseTime},
				{ProviderAlias: "a", ProviderType: "openai", BackendModelID: "gpt-4", PromptTokens: 100, At: nextHour},
			},
			wantBuckets: 2,
		},
		{
			name: "different model splits",
			observations: []Observation{
				{ProviderAlias: "a", ProviderType: "openai", BackendModelID: "gpt-4", PromptTokens: 100, At: baseTime},
				{ProviderAlias: "a", ProviderType: "openai", BackendModelID: "gpt-3.5", PromptTokens: 100, At: baseTime},
			},
			wantBuckets: 2,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			isolateTest(t)
			r := newTestRecorder(t, fixedClock(baseTime))
			for _, obs := range tc.observations {
				r.Record(obs)
			}
			if got := len(r.buckets); got != tc.wantBuckets {
				t.Errorf("got %d buckets, want %d", got, tc.wantBuckets)
			}
		})
	}
}

func TestRecord_tokenMath(t *testing.T) {
	tests := []struct {
		name            string
		obs             Observation
		wantInput       int
		wantCacheRead   int
		wantCacheCreate int
		wantCompletion  int
		wantRequests    int
	}{
		{
			name:           "no cache tokens",
			obs:            Observation{PromptTokens: 100, CompletionTokens: 20, At: baseTime},
			wantInput:      100,
			wantCompletion: 20,
			wantRequests:   1,
		},
		{
			name:           "with cache read",
			obs:            Observation{PromptTokens: 100, CacheReadTokens: 60, CompletionTokens: 20, At: baseTime},
			wantInput:      40,
			wantCacheRead:  60,
			wantCompletion: 20,
			wantRequests:   1,
		},
		{
			name:            "with cache create",
			obs:             Observation{PromptTokens: 100, CacheCreateTokens: 80, CompletionTokens: 10, At: baseTime},
			wantInput:       20,
			wantCacheCreate: 80,
			wantCompletion:  10,
			wantRequests:    1,
		},
		{
			name:            "negative non-cached clamped to zero",
			obs:             Observation{PromptTokens: 50, CacheReadTokens: 40, CacheCreateTokens: 30, At: baseTime},
			wantInput:       0,
			wantCacheRead:   40,
			wantCacheCreate: 30,
			wantRequests:    1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			isolateTest(t)
			r := newTestRecorder(t, fixedClock(baseTime))
			r.Record(tc.obs)

			key := bucketKey{
				hourUnix: hourStart.Unix(),
			}
			b := r.buckets[key]
			if b == nil {
				t.Fatal("expected bucket to exist")
			}
			if b.InputTokens != tc.wantInput {
				t.Errorf("InputTokens: got %d, want %d", b.InputTokens, tc.wantInput)
			}
			if b.CacheReadTokens != tc.wantCacheRead {
				t.Errorf("CacheReadTokens: got %d, want %d", b.CacheReadTokens, tc.wantCacheRead)
			}
			if b.CacheCreateTokens != tc.wantCacheCreate {
				t.Errorf("CacheCreateTokens: got %d, want %d", b.CacheCreateTokens, tc.wantCacheCreate)
			}
			if b.CompletionTokens != tc.wantCompletion {
				t.Errorf("CompletionTokens: got %d, want %d", b.CompletionTokens, tc.wantCompletion)
			}
			if b.Requests != tc.wantRequests {
				t.Errorf("Requests: got %d, want %d", b.Requests, tc.wantRequests)
			}
		})
	}
}

func TestRecord_zeroAtUsesClockHour(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{PromptTokens: 10})

	key := bucketKey{hourUnix: hourStart.Unix()}
	if r.buckets[key] == nil {
		t.Error("expected bucket keyed to clock hour")
	}
}

func TestRecord_mergeAccumulates(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{
		ProviderAlias: "x", ProviderType: "openai", BackendModelID: "m",
		PromptTokens: 100, CacheReadTokens: 10, CompletionTokens: 5, At: baseTime,
	})
	r.Record(Observation{
		ProviderAlias: "x", ProviderType: "openai", BackendModelID: "m",
		PromptTokens: 200, CacheReadTokens: 20, CompletionTokens: 8, At: baseTime.Add(20 * time.Minute),
	})

	key := bucketKey{providerAlias: "x", providerType: "openai", backendModelID: "m", hourUnix: hourStart.Unix()}
	b := r.buckets[key]
	if b == nil {
		t.Fatal("expected merged bucket")
	}
	if b.Requests != 2 {
		t.Errorf("Requests: got %d, want 2", b.Requests)
	}
	if b.InputTokens != (90 + 180) {
		t.Errorf("InputTokens: got %d, want 270", b.InputTokens)
	}
	if b.CacheReadTokens != 30 {
		t.Errorf("CacheReadTokens: got %d, want 30", b.CacheReadTokens)
	}
	if b.CompletionTokens != 13 {
		t.Errorf("CompletionTokens: got %d, want 13", b.CompletionTokens)
	}
}

func TestWindow(t *testing.T) {
	tests := []struct {
		name          string
		observations  []Observation
		window        time.Duration
		clockTime     time.Time
		wantRows      int
		wantRequests  int
		wantInput     int
		wantCacheRead int
	}{
		{
			name: "observations within window included",
			observations: []Observation{
				{ProviderAlias: "a", ProviderType: "t", BackendModelID: "m", PromptTokens: 100, CacheReadTokens: 20, At: baseTime},
			},
			window:        2 * time.Hour,
			clockTime:     baseTime,
			wantRows:      1,
			wantRequests:  1,
			wantInput:     80,
			wantCacheRead: 20,
		},
		{
			name: "observation outside window excluded",
			observations: []Observation{
				{ProviderAlias: "a", ProviderType: "t", BackendModelID: "m", PromptTokens: 100, At: prevHour.Add(-time.Hour)},
				{ProviderAlias: "a", ProviderType: "t", BackendModelID: "m", PromptTokens: 50, At: baseTime},
			},
			window:       1 * time.Hour,
			clockTime:    baseTime,
			wantRows:     1,
			wantRequests: 1,
			wantInput:    50,
		},
		{
			name: "multiple groups in window produce multiple rows",
			observations: []Observation{
				{ProviderAlias: "a", ProviderType: "t", BackendModelID: "m1", PromptTokens: 100, At: baseTime},
				{ProviderAlias: "a", ProviderType: "t", BackendModelID: "m2", PromptTokens: 200, At: baseTime},
			},
			window:    2 * time.Hour,
			clockTime: baseTime,
			wantRows:  2,
		},
		{
			name:         "empty recorder returns empty report",
			observations: nil,
			window:       1 * time.Hour,
			clockTime:    baseTime,
			wantRows:     0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			isolateTest(t)
			r := newTestRecorder(t, fixedClock(tc.clockTime))
			for _, obs := range tc.observations {
				r.Record(obs)
			}
			report := r.Window(tc.window)
			if got := len(report.Rows); got != tc.wantRows {
				t.Errorf("rows: got %d, want %d", got, tc.wantRows)
			}
			if tc.wantRows == 1 {
				row := report.Rows[0]
				if row.Requests != tc.wantRequests {
					t.Errorf("Requests: got %d, want %d", row.Requests, tc.wantRequests)
				}
				if row.InputTokens != tc.wantInput {
					t.Errorf("InputTokens: got %d, want %d", row.InputTokens, tc.wantInput)
				}
				if row.CacheReadTokens != tc.wantCacheRead {
					t.Errorf("CacheReadTokens: got %d, want %d", row.CacheReadTokens, tc.wantCacheRead)
				}
			}
		})
	}
}

func TestHitRate(t *testing.T) {
	tests := []struct {
		name     string
		totals   Totals
		wantRate float64
		wantOK   bool
	}{
		{
			name:     "zero cache read, positive input makes a reported cache data point of 0.0, ok true",
			totals:   Totals{InputTokens: 100, CacheReadTokens: 0, CacheCreateTokens: 0, CacheReportedInputTokens: 100},
			wantRate: 0.0,
			wantOK:   true,
		},
		{
			name:     "all cache read makes 1.0",
			totals:   Totals{InputTokens: 0, CacheReadTokens: 100, CacheCreateTokens: 0, CacheReportedInputTokens: 100},
			wantRate: 1.0,
			wantOK:   true,
		},
		{
			name:     "mixed cache and input",
			totals:   Totals{InputTokens: 75, CacheReadTokens: 25, CacheCreateTokens: 0, CacheReportedInputTokens: 100},
			wantRate: 0.25,
			wantOK:   true,
		},
		{
			name:     "no request reported cache data makes ok false, no NaN",
			totals:   Totals{InputTokens: 100, CacheReadTokens: 0, CacheCreateTokens: 0},
			wantRate: 0.0,
			wantOK:   false,
		},
		{
			name:     "cache create counts in denominator",
			totals:   Totals{InputTokens: 0, CacheReadTokens: 50, CacheCreateTokens: 50, CacheReportedInputTokens: 100},
			wantRate: 0.5,
			wantOK:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rate, ok := tc.totals.HitRate()
			if ok != tc.wantOK {
				t.Errorf("ok: got %v, want %v", ok, tc.wantOK)
			}
			if rate != tc.wantRate {
				t.Errorf("rate: got %v, want %v", rate, tc.wantRate)
			}
		})
	}
}

func TestSessionReport(t *testing.T) {
	tests := []struct {
		name           string
		observations   []Observation
		wantCacheRead  int64
		wantTotalInput int64
		wantHitRateOK  bool
		wantHitRate    float64
	}{
		{
			name:          "no observations",
			wantHitRateOK: false,
		},
		{
			name: "only non-cached tokens, cache unreported",
			observations: []Observation{
				{PromptTokens: 100, CompletionTokens: 20, At: baseTime},
			},
			wantCacheRead:  0,
			wantTotalInput: 100,
			wantHitRateOK:  false,
		},
		{
			name: "only non-cached tokens, provider reported zero cache",
			observations: []Observation{
				{PromptTokens: 100, CompletionTokens: 20, CacheReported: true, At: baseTime},
			},
			wantCacheRead:  0,
			wantTotalInput: 100,
			wantHitRateOK:  true,
			wantHitRate:    0.0,
		},
		{
			name: "mixed cache read across multiple obs",
			observations: []Observation{
				{PromptTokens: 100, CacheReadTokens: 60, At: baseTime},
				{PromptTokens: 200, CacheReadTokens: 100, At: nextHour},
			},
			// obs1: nonCached=40, obs2: nonCached=100
			// sessionCacheRead = 60+100=160
			// sessionTotalInput = (40+60+0)+(100+100+0) = 100+200 = 300
			wantCacheRead:  160,
			wantTotalInput: 300,
			wantHitRateOK:  true,
			wantHitRate:    float64(160) / float64(300),
		},
		{
			name: "negative non-cached clamped; session counters still correct",
			observations: []Observation{
				{PromptTokens: 10, CacheReadTokens: 40, CacheCreateTokens: 30, At: baseTime},
			},
			// nonCached = 10-40-30 = -60 → clamped to 0
			// sessionCacheRead = 40
			// sessionTotalInput = 0 + 40 + 30 = 70
			wantCacheRead:  40,
			wantTotalInput: 70,
			wantHitRateOK:  true,
			wantHitRate:    float64(40) / float64(70),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			isolateTest(t)
			r := newTestRecorder(t, fixedClock(baseTime))
			for _, obs := range tc.observations {
				r.Record(obs)
			}
			sr := r.SessionReport()
			if sr.CacheReadTokens != tc.wantCacheRead {
				t.Errorf("CacheReadTokens: got %d, want %d", sr.CacheReadTokens, tc.wantCacheRead)
			}
			if sr.TotalInputTokens != tc.wantTotalInput {
				t.Errorf("TotalInputTokens: got %d, want %d", sr.TotalInputTokens, tc.wantTotalInput)
			}
			rate, ok := sr.HitRate()
			if ok != tc.wantHitRateOK {
				t.Errorf("HitRate ok: got %v, want %v", ok, tc.wantHitRateOK)
			}
			if ok && rate != tc.wantHitRate {
				t.Errorf("HitRate rate: got %v, want %v", rate, tc.wantHitRate)
			}
		})
	}
}

// TestRecord_fix0RegressionRecorderAlreadyCorrect documents that the
// recorder's hit-rate math was already correct before issue #490's Fix 0
// (which only touched internal/agent's turn_progression.go accumulation).
// For a turn with 100 total prompt tokens where 50 were served from cache,
// the recorded hit rate must be 50/100 = 50%, not 50/150.
func TestSessionReportFor_lastRequestAndMergedWindowRows(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{ProviderAlias: "p", BackendModelID: "m", PromptTokens: 100, CacheReadTokens: 50, Source: SourceParent, At: baseTime})
	r.Record(Observation{ProviderAlias: "p", BackendModelID: "m", PromptTokens: 200, CacheReadTokens: 100, Source: SourceParent, At: baseTime})
	r.Record(Observation{ProviderAlias: "p", BackendModelID: "m", PromptTokens: 20, Source: SourceAdvisor, At: baseTime})

	parent := r.SessionReportFor(SourceParent)
	if parent.LastCacheReadTokens != 100 || parent.LastTotalInputTokens != 200 {
		t.Fatalf("parent last input = %d/%d, want 100/200", parent.LastCacheReadTokens, parent.LastTotalInputTokens)
	}
	if rate, ok := parent.LastHitRate(); !ok || rate != 0.5 {
		t.Fatalf("parent last rate = %v, %v; want 0.5, true", rate, ok)
	}
	if got := r.SessionReport(); got.LastCacheReadTokens != 0 || got.LastTotalInputTokens != 0 {
		t.Fatalf("blended last fields = %d/%d, want zero", got.LastCacheReadTokens, got.LastTotalInputTokens)
	}
	report := r.Window(time.Hour)
	if len(report.Rows) != 1 {
		t.Fatalf("window rows = %d, want 1 merged model row", len(report.Rows))
	}
	row := report.Rows[0]
	if row.Requests != 3 || row.InputTokens != 170 || row.CacheReadTokens != 150 {
		t.Fatalf("window row totals = %+v, want 3 requests, 170 uncached, 150 cache read", row.Totals)
	}
	wantSources := []SourceTotals{
		{Source: SourceParent, Totals: Totals{
			Requests: 2, InputTokens: 150, CacheReadTokens: 150,
			CacheReportedRequests: 2, CacheReportedInputTokens: 300, UnpricedRequests: 2,
		}},
		{Source: SourceAdvisor, Totals: Totals{Requests: 1, InputTokens: 20, UnpricedRequests: 1}},
	}
	if !reflect.DeepEqual(row.Sources, wantSources) {
		t.Fatalf("window row sources = %+v, want %+v", row.Sources, wantSources)
	}
}

func TestRecord_fix0RegressionRecorderAlreadyCorrect(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{PromptTokens: 100, CacheReadTokens: 50, At: baseTime})

	sr := r.SessionReport()
	rate, ok := sr.HitRate()
	if !ok {
		t.Fatal("HitRate ok = false, want true")
	}
	if rate != 0.5 {
		t.Fatalf("HitRate rate = %v, want 0.5", rate)
	}
}

func TestSessionReport_independentOfBuckets(t *testing.T) {
	isolateTest(t)
	// Record observations that span two hours (two buckets) and one observation in the future.
	// SessionReport must reflect ALL observations, while Window(1h) will exclude old ones.
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{PromptTokens: 100, CacheReadTokens: 50, At: prevHour})
	r.Record(Observation{PromptTokens: 200, CacheReadTokens: 100, At: baseTime})

	sr := r.SessionReport()
	// Both observations counted in session
	if sr.CacheReadTokens != 150 {
		t.Errorf("CacheReadTokens: got %d, want 150", sr.CacheReadTokens)
	}
	if sr.TotalInputTokens != 300 {
		t.Errorf("TotalInputTokens: got %d, want 300", sr.TotalInputTokens)
	}

	// Window only covers recent hour; old observation should be excluded
	report := r.Window(30 * time.Minute)
	if len(report.Rows) != 1 {
		t.Fatalf("Window rows: got %d, want 1", len(report.Rows))
	}
	got := report.Rows[0].Totals
	want := Totals{
		Requests: 1, InputTokens: 100, CacheReadTokens: 100,
		CacheReportedRequests: 1, CacheReportedInputTokens: 200, UnpricedRequests: 1,
	}
	if got != want {
		t.Errorf("Window row totals: got %+v, want %+v", got, want)
	}
}

func TestSessionReportFor_perSourceIsolation(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{PromptTokens: 100, CacheReadTokens: 50, Source: SourceParent, At: baseTime})
	r.Record(Observation{PromptTokens: 200, CacheReadTokens: 20, Source: SourceSubAgent, At: baseTime})

	parent := r.SessionReportFor(SourceParent)
	if parent.CacheReadTokens != 50 {
		t.Errorf("parent CacheReadTokens: got %d, want 50", parent.CacheReadTokens)
	}
	if parent.TotalInputTokens != 100 {
		t.Errorf("parent TotalInputTokens: got %d, want 100", parent.TotalInputTokens)
	}

	subAgent := r.SessionReportFor(SourceSubAgent)
	if subAgent.CacheReadTokens != 20 {
		t.Errorf("sub-agent CacheReadTokens: got %d, want 20", subAgent.CacheReadTokens)
	}
	if subAgent.TotalInputTokens != 200 {
		t.Errorf("sub-agent TotalInputTokens: got %d, want 200", subAgent.TotalInputTokens)
	}

	advisor := r.SessionReportFor(SourceAdvisor)
	if advisor.CacheReadTokens != 0 || advisor.TotalInputTokens != 0 {
		t.Errorf("advisor report should be empty, got %+v", advisor)
	}

	blended := r.SessionReport()
	if blended.CacheReadTokens != 70 {
		t.Errorf("blended CacheReadTokens: got %d, want 70", blended.CacheReadTokens)
	}
	if blended.TotalInputTokens != 300 {
		t.Errorf("blended TotalInputTokens: got %d, want 300", blended.TotalInputTokens)
	}
}

func TestSessionReportFor_lastCallKindPerSource(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{PromptTokens: 100, Source: SourceParent, CallKind: CallKindCompaction, At: baseTime})
	r.Record(Observation{PromptTokens: 100, Source: SourceSubAgent, At: baseTime})

	if got := r.SessionReportFor(SourceParent).LastCallKind; got != CallKindCompaction {
		t.Errorf("parent LastCallKind = %v, want %v", got, CallKindCompaction)
	}
	if got := r.SessionReportFor(SourceSubAgent).LastCallKind; got != CallKindNormal {
		t.Errorf("sub-agent LastCallKind = %v, want %v (parent compaction must not leak)", got, CallKindNormal)
	}
	if got := r.SessionReport().LastCallKind; got != CallKindNormal {
		t.Errorf("blended LastCallKind = %v, want zero value", got)
	}

	// A later normal request becomes the latest kind again.
	r.Record(Observation{PromptTokens: 100, Source: SourceParent, CallKind: CallKindNormal, At: baseTime})
	if got := r.SessionReportFor(SourceParent).LastCallKind; got != CallKindNormal {
		t.Errorf("parent LastCallKind after normal request = %v, want %v", got, CallKindNormal)
	}

	r.ResetSession()
	if got := r.SessionReportFor(SourceParent).LastCallKind; got != CallKindNormal {
		t.Errorf("parent LastCallKind after reset = %v, want %v", got, CallKindNormal)
	}
}

func TestRecord_sourceSplitsBucketsButNotWindowedRows(t *testing.T) {
	isolateTest(t)
	r := newTestRecorder(t, fixedClock(baseTime))
	r.Record(Observation{
		ProviderAlias: "x", ProviderType: "openai", BackendModelID: "m",
		PromptTokens: 100, Source: SourceParent, At: baseTime,
	})
	r.Record(Observation{
		ProviderAlias: "x", ProviderType: "openai", BackendModelID: "m",
		PromptTokens: 50, Source: SourceSubAgent, At: baseTime,
	})

	if got := len(r.buckets); got != 2 {
		t.Fatalf("buckets: got %d, want 2 (source splits buckets so the store can break results down by call surface)", got)
	}

	parentKey := bucketKey{providerAlias: "x", providerType: "openai", backendModelID: "m", hourUnix: hourStart.Unix(), source: SourceParent}
	subAgentKey := bucketKey{providerAlias: "x", providerType: "openai", backendModelID: "m", hourUnix: hourStart.Unix(), source: SourceSubAgent}
	if b := r.buckets[parentKey]; b == nil || b.InputTokens != 100 {
		t.Fatalf("parent bucket: got %+v, want InputTokens 100", b)
	}
	if b := r.buckets[subAgentKey]; b == nil || b.InputTokens != 50 {
		t.Fatalf("sub-agent bucket: got %+v, want InputTokens 50", b)
	}

	report := r.Window(time.Hour)
	if len(report.Rows) != 1 {
		t.Fatalf("Window rows: got %d, want 1 (source must not split windowed rows)", len(report.Rows))
	}
	if report.Rows[0].InputTokens != 150 {
		t.Errorf("Window InputTokens: got %d, want 150", report.Rows[0].InputTokens)
	}
}
