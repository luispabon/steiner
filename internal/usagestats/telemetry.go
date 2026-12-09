package usagestats

import (
	"encoding/json"
	"log/slog"
	"os"
	"sync"
	"time"
)

// TelemetryEnvVar names the environment variable holding a JSONL path. When
// set, every recorded Observation is appended to that file as one JSON line.
// This exists to make per-turn cache behaviour observable in
// headless runs, where the TUI's /token-stats view is unavailable and the
// persisted store only keeps hour-bucketed aggregates.
const TelemetryEnvVar = "STEINER_USAGE_TELEMETRY"

// TelemetryRunEnvVar names the environment variable holding a run identifier
// stamped onto every telemetry line, so lines from separate runs sharing one
// file can be told apart.
const TelemetryRunEnvVar = "STEINER_USAGE_TELEMETRY_RUN"

// telemetryLine is one usage record in the JSONL telemetry file.
type telemetryLine struct {
	Kind              string `json:"kind"`
	Timestamp         string `json:"ts"`
	RunID             string `json:"run_id,omitempty"`
	Seq               int64  `json:"seq"`
	Source            string `json:"source"`
	ProviderAlias     string `json:"provider_alias,omitempty"`
	ProviderType      string `json:"provider_type,omitempty"`
	BackendModelID    string `json:"backend_model_id,omitempty"`
	PromptTokens      int    `json:"prompt_tokens"`
	CacheReadTokens   int    `json:"cache_read_tokens"`
	CacheCreateTokens int    `json:"cache_create_tokens"`
	CompletionTokens  int    `json:"completion_tokens"`
	ReasoningTokens   int    `json:"reasoning_tokens,omitempty"`
	CacheReported     bool   `json:"cache_reported,omitempty"`
	CostMicroUSD      int64  `json:"cost_micro_usd,omitempty"`
}

// telemetry appends JSON lines to a file. A nil *telemetry writes nothing, so
// callers need no enabled check. A closed writer drops records and warns once,
// since a record arriving after Recorder.Close means shutdown outlived a
// producer and its line is lost.
type telemetry struct {
	mu    sync.Mutex
	file  *os.File
	path  string
	runID string
	// warnedClosed is guarded by mu: the warning for records arriving after
	// close fires once per writer, not once per dropped line.
	warnedClosed bool
	// seq is guarded by mu: the increment and the append it orders must happen
	// in the same critical section, otherwise a later-recorded line can win the
	// race to disk and the file's seq order stops matching its line order.
	seq int64
}

// newTelemetryFromEnv returns a telemetry writer when TelemetryEnvVar names a
// writable path, and nil otherwise. A path that cannot be opened is reported
// and downgraded to nil rather than failing the run, since telemetry is
// diagnostic and must never take a session down.
func newTelemetryFromEnv() *telemetry {
	path := os.Getenv(TelemetryEnvVar)
	if path == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		slog.Warn("open usage telemetry file", "path", path, "error", err)
		return nil
	}
	return &telemetry{file: f, path: path, runID: os.Getenv(TelemetryRunEnvVar)}
}

// record appends one observation. costMicroUSD is the cost the recorder
// resolved for it, so a provider-reported and an estimated cost both appear.
// reasoningTokens and cacheReported are the values Record normalized, so the
// line agrees with the bucket the same observation lands in. Safe on a nil
// receiver; a closed writer drops the observation and warns once.
func (t *telemetry) record(obs Observation, at time.Time, costMicroUSD int64, reasoningTokens int, cacheReported bool) {
	if t == nil {
		return
	}
	line := telemetryLine{
		Kind:              "usage",
		Timestamp:         at.UTC().Format(time.RFC3339Nano),
		RunID:             t.runID,
		Source:            sourceName(obs.Source),
		ProviderAlias:     obs.ProviderAlias,
		ProviderType:      obs.ProviderType,
		BackendModelID:    obs.BackendModelID,
		PromptTokens:      obs.PromptTokens,
		CacheReadTokens:   obs.CacheReadTokens,
		CacheCreateTokens: obs.CacheCreateTokens,
		CompletionTokens:  obs.CompletionTokens,
		ReasoningTokens:   reasoningTokens,
		CacheReported:     cacheReported,
		CostMicroUSD:      costMicroUSD,
	}
	// Logging happens after mu is released, matching persistWriter.add: a slog
	// handler must never run under the writer mutex.
	t.mu.Lock()
	if t.file == nil {
		warn := !t.warnedClosed
		t.warnedClosed = true
		t.mu.Unlock()
		if warn {
			slog.Warn("drop usage telemetry record after close", "path", t.path)
		}
		return
	}
	t.seq++
	line.Seq = t.seq
	encoded, err := json.Marshal(line)
	if err != nil {
		t.mu.Unlock()
		slog.Warn("marshal usage telemetry line", "error", err)
		return
	}
	_, writeErr := t.file.Write(append(encoded, '\n'))
	t.mu.Unlock()
	if writeErr != nil {
		slog.Warn("write usage telemetry line", "error", writeErr)
	}
}

// close releases the telemetry file and marks the writer closed, so later
// records write nothing. It runs under mu, so a record in flight either
// completes before the file is closed or observes the closed writer. Safe on a
// nil receiver; repeated calls are no-ops returning nil.
func (t *telemetry) close() error {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.file == nil {
		return nil
	}
	err := t.file.Close()
	t.file = nil
	return err
}

func sourceName(s Source) string {
	switch s {
	case SourceSubAgent:
		return "sub_agent"
	case SourceAdvisor:
		return "advisor"
	case SourceParent:
		return "parent"
	default:
		return "unknown"
	}
}

// parseSourceName reverses sourceName for decoding storeEntry.Source written
// under schema version 2, where every entry carries an explicit source
// string. Callers decoding a legacySchemaVersion file (which predates the
// Source field and always decodes ent.Source as "") must not call this —
// use SourceUnknown directly, since "" here would otherwise misattribute
// pre-upgrade aggregate history as SourceParent. "unknown" strings are
// recognized and mapped to SourceUnknown. An unrecognized non-empty
// string (which should not occur from this package's own writer) falls
// back to SourceParent, matching the zero-value "unspecified" convention.
func parseSourceName(s string) Source {
	switch s {
	case "sub_agent":
		return SourceSubAgent
	case "advisor":
		return SourceAdvisor
	case "parent":
		return SourceParent
	case "unknown":
		return SourceUnknown
	default:
		return SourceParent
	}
}
