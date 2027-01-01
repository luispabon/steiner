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

// lenientStrings decodes a JSON array of strings, keeping the string elements
// and dropping the rest so one bad entry never discards the whole list.
type lenientStrings struct{ Value []string }

func (l *lenientStrings) UnmarshalJSON(data []byte) error {
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil // non-array values are intentionally ignored
	}
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			out = append(out, s)
		}
	}
	l.Value = out
	return nil
}

// openAICapabilities holds the vendor "capabilities" object some local
// servers (Radiance) publish on /v1/models.
type openAICapabilities struct {
	ReasoningEfforts lenientStrings `json:"reasoning_efforts"`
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
