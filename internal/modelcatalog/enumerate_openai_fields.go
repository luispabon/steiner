package modelcatalog

import (
	"encoding/json"
	"math"
	"strings"
)

// lenient decodes T and silently keeps the zero value on any type mismatch,
// so an unexpected extension field never fails model enumeration.
type lenient[T any] struct{ Value T }

func (l *lenient[T]) UnmarshalJSON(data []byte) error {
	var v T
	if err := json.Unmarshal(data, &v); err == nil {
		l.Value = v
	}
	return nil // mismatches are intentionally ignored
}

// openAICapabilities holds the vendor "capabilities" object some local
// servers (Radiance) publish on /v1/models.
type openAICapabilities struct {
	ReasoningEfforts lenient[[]string] `json:"reasoning_efforts"`
}

func contextFromMaxModelLen(v float64) int {
	if v < 1 || v > math.MaxInt32 || v != math.Trunc(v) {
		return 0
	}
	return int(v)
}

func cleanEfforts(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, e := range in {
		e = strings.TrimSpace(e)
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		out = append(out, e)
	}
	return out
}
