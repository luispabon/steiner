package builtin

import (
	"math"
	"strconv"
	"testing"
	"time"
)

func TestNormalizeRead(t *testing.T) {
	t.Run("defaults offset to 1 and limit to defaultReadLimit", func(t *testing.T) {
		in := &ReadInput{}
		normalizeRead(in)
		if in.Offset != 1 {
			t.Errorf("Offset = %d, want 1", in.Offset)
		}
		if in.Limit != defaultReadLimit {
			t.Errorf("Limit = %d, want %d", in.Limit, defaultReadLimit)
		}
	})

	t.Run("caps limit at maxReadLimit", func(t *testing.T) {
		in := &ReadInput{Offset: 1, Limit: 2000}
		normalizeRead(in)
		if in.Limit != maxReadLimit {
			t.Errorf("Limit = %d, want %d", in.Limit, maxReadLimit)
		}
	})

	t.Run("preserves valid offset", func(t *testing.T) {
		in := &ReadInput{Offset: 10, Limit: 50}
		normalizeRead(in)
		if in.Offset != 10 {
			t.Errorf("Offset = %d, want 10", in.Offset)
		}
	})

	t.Run("corrects zero offset to 1", func(t *testing.T) {
		in := &ReadInput{Offset: 0, Limit: 50}
		normalizeRead(in)
		if in.Offset != 1 {
			t.Errorf("Offset = %d, want 1", in.Offset)
		}
	})

	t.Run("corrects negative offset to 1", func(t *testing.T) {
		in := &ReadInput{Offset: -5, Limit: 50}
		normalizeRead(in)
		if in.Offset != 1 {
			t.Errorf("Offset = %d, want 1", in.Offset)
		}
	})
}

func TestNormalizeGlob(t *testing.T) {
	t.Run("defaults offset to 0 and limit to defaultGlobLimit", func(t *testing.T) {
		in := &GlobInput{}
		normalizeGlob(in)
		if in.Offset != 0 {
			t.Errorf("Offset = %d, want 0", in.Offset)
		}
		if in.Limit != defaultGlobLimit {
			t.Errorf("Limit = %d, want %d", in.Limit, defaultGlobLimit)
		}
	})

	t.Run("caps limit at maxGlobLimit", func(t *testing.T) {
		in := &GlobInput{Offset: 0, Limit: 2000}
		normalizeGlob(in)
		if in.Limit != maxGlobLimit {
			t.Errorf("Limit = %d, want %d", in.Limit, maxGlobLimit)
		}
	})

	t.Run("corrects negative offset to 0", func(t *testing.T) {
		in := &GlobInput{Offset: -1, Limit: 50}
		normalizeGlob(in)
		if in.Offset != 0 {
			t.Errorf("Offset = %d, want 0", in.Offset)
		}
	})
}

func TestNormalizeGrep(t *testing.T) {
	t.Run("defaults head_limit to defaultGrepHeadLimit", func(t *testing.T) {
		in := &GrepInput{}
		normalizeGrep(in)
		if in.HeadLimit != defaultGrepHeadLimit {
			t.Errorf("HeadLimit = %d, want %d", in.HeadLimit, defaultGrepHeadLimit)
		}
	})

	t.Run("caps head_limit at maxGrepHeadLimit", func(t *testing.T) {
		in := &GrepInput{HeadLimit: 1000}
		normalizeGrep(in)
		if in.HeadLimit != maxGrepHeadLimit {
			t.Errorf("HeadLimit = %d, want %d", in.HeadLimit, maxGrepHeadLimit)
		}
	})

	t.Run("defaults offset to 0", func(t *testing.T) {
		in := &GrepInput{}
		normalizeGrep(in)
		if in.Offset != 0 {
			t.Errorf("Offset = %d, want 0", in.Offset)
		}
	})

	t.Run("corrects negative offset to 0", func(t *testing.T) {
		in := &GrepInput{Offset: -5}
		normalizeGrep(in)
		if in.Offset != 0 {
			t.Errorf("Offset = %d, want 0", in.Offset)
		}
	})
}

func TestNormalizeBash(t *testing.T) {
	t.Run("defaults timeout and max_output_bytes", func(t *testing.T) {
		in := &BashInput{}
		normalizeBash(in, defaultBashTimeoutCapSeconds)
		if in.TimeoutSeconds != defaultBashTimeoutSeconds {
			t.Errorf("TimeoutSeconds = %d, want %d", in.TimeoutSeconds, defaultBashTimeoutSeconds)
		}
		if in.MaxOutputBytes != 12288 {
			t.Errorf("MaxOutputBytes = %d, want 12288", in.MaxOutputBytes)
		}
		if in.RawOutput {
			t.Error("RawOutput = true, want false")
		}
	})

	t.Run("caps timeout at configured cap", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: 500}
		normalizeBash(in, 300)
		if in.TimeoutSeconds != 300 {
			t.Errorf("TimeoutSeconds = %d, want 300", in.TimeoutSeconds)
		}
	})

	t.Run("preserves request equal to configured cap", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: 300}
		normalizeBash(in, 300)
		if in.TimeoutSeconds != 300 {
			t.Errorf("TimeoutSeconds = %d, want 300", in.TimeoutSeconds)
		}
	})

	t.Run("preserves request equal to configured 600s cap", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: 600}
		normalizeBash(in, 600)
		if in.TimeoutSeconds != 600 {
			t.Errorf("TimeoutSeconds = %d, want 600", in.TimeoutSeconds)
		}
	})

	t.Run("clamps request above configured 600s cap", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: 900}
		normalizeBash(in, 600)
		if in.TimeoutSeconds != 600 {
			t.Errorf("TimeoutSeconds = %d, want 600", in.TimeoutSeconds)
		}
	})

	t.Run("clamps request above a cap above 600s", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: 7200}
		normalizeBash(in, 3600)
		if in.TimeoutSeconds != 3600 {
			t.Errorf("TimeoutSeconds = %d, want 3600", in.TimeoutSeconds)
		}
	})

	t.Run("defaults request to cap when cap is below 120", func(t *testing.T) {
		in := &BashInput{}
		normalizeBash(in, 10)
		if in.TimeoutSeconds != 10 {
			t.Errorf("TimeoutSeconds = %d, want 10", in.TimeoutSeconds)
		}
	})

	t.Run("clamps negative request to cap below the 120s default", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: -5}
		normalizeBash(in, 10)
		if in.TimeoutSeconds != 10 {
			t.Errorf("TimeoutSeconds = %d, want 10", in.TimeoutSeconds)
		}
	})

	t.Run("very large request clamps without overflow", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: math.MaxInt}
		normalizeBash(in, 300)
		if in.TimeoutSeconds != 300 {
			t.Errorf("TimeoutSeconds = %d, want 300", in.TimeoutSeconds)
		}
	})

	t.Run("caps max_output_bytes at maxBashMaxOutputBytes", func(t *testing.T) {
		in := &BashInput{MaxOutputBytes: 500000}
		normalizeBash(in, defaultBashTimeoutCapSeconds)
		if in.MaxOutputBytes != 32768 {
			t.Errorf("MaxOutputBytes = %d, want 32768", in.MaxOutputBytes)
		}
	})

	t.Run("preserves valid values", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: 10, MaxOutputBytes: 5000, RawOutput: true}
		normalizeBash(in, defaultBashTimeoutCapSeconds)
		if in.TimeoutSeconds != 10 {
			t.Errorf("TimeoutSeconds = %d, want 10", in.TimeoutSeconds)
		}
		if in.MaxOutputBytes != 5000 || !in.RawOutput {
			t.Errorf("MaxOutputBytes, RawOutput = %d, %v, want 5000, true", in.MaxOutputBytes, in.RawOutput)
		}
	})

	t.Run("corrects zero timeout to default", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: 0, MaxOutputBytes: 100}
		normalizeBash(in, defaultBashTimeoutCapSeconds)
		if in.TimeoutSeconds != defaultBashTimeoutSeconds {
			t.Errorf("TimeoutSeconds = %d, want %d", in.TimeoutSeconds, defaultBashTimeoutSeconds)
		}
	})

	t.Run("corrects negative timeout to default", func(t *testing.T) {
		in := &BashInput{TimeoutSeconds: -1}
		normalizeBash(in, defaultBashTimeoutCapSeconds)
		if in.TimeoutSeconds != defaultBashTimeoutSeconds {
			t.Errorf("TimeoutSeconds = %d, want %d", in.TimeoutSeconds, defaultBashTimeoutSeconds)
		}
	})
}

func TestResolveBashTimeoutCapSeconds(t *testing.T) {
	tests := []struct {
		name string
		cap  time.Duration
		want int
	}{
		{"zero falls back to 120", 0, defaultBashTimeoutCapSeconds},
		{"negative falls back to 120", -1 * time.Second, defaultBashTimeoutCapSeconds},
		{"sub-second falls back to 120", 1500 * time.Millisecond, defaultBashTimeoutCapSeconds},
		{"default 120 preserved", 120 * time.Second, 120},
		{"configured 300 preserved", 300 * time.Second, 300},
		{"configured 600 preserved", 600 * time.Second, 600},
		{"above the former 600s ceiling preserved", 900 * time.Second, 900},
		{"long unattended timeout preserved", 6 * time.Hour, 21600},
		{"fractional above 600 falls back to 120", 601*time.Second + 500*time.Millisecond, defaultBashTimeoutCapSeconds},
		{"duration maximum with fractional nanoseconds falls back to 120", time.Duration(math.MaxInt64), defaultBashTimeoutCapSeconds},
		{"below default preserved", 10 * time.Second, 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolveBashTimeoutCapSeconds(tt.cap); got != tt.want {
				t.Errorf("resolveBashTimeoutCapSeconds(%v) = %d, want %d", tt.cap, got, tt.want)
			}
		})
	}
}

// TestResolveBashTimeoutCapSecondsPlatformLimit proves the resolved cap stays
// convertible to a positive time.Duration, and that on 32-bit platforms a cap
// above the int range clamps to the representable limit.
func TestResolveBashTimeoutCapSecondsPlatformLimit(t *testing.T) {
	boundary := time.Duration(maxBashTimeoutSeconds) * time.Second
	got := resolveBashTimeoutCapSeconds(boundary)
	if got != int(maxBashTimeoutSeconds) {
		t.Fatalf("resolved cap = %d, want %d", got, int(maxBashTimeoutSeconds))
	}
	if d := time.Duration(got) * time.Second; d <= 0 || d/time.Second != time.Duration(got) {
		t.Errorf("time.Duration(%d) * time.Second = %v, want a positive exact duration", got, d)
	}

	if strconv.IntSize == 32 {
		overSeconds := maxBashTimeoutSeconds + 1
		over := time.Duration(overSeconds) * time.Second
		if got := resolveBashTimeoutCapSeconds(over); got != int(maxBashTimeoutSeconds) {
			t.Errorf("32-bit cap above int range resolved to %d, want %d", got, int(maxBashTimeoutSeconds))
		}
	}
}
