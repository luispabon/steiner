package output

import "strings"

// AdvisorStartedEvent records a stronger-model advisor call beginning.
type AdvisorStartedEvent struct {
	Model     string   `json:"model,omitempty"`
	UseNumber int      `json:"use_number"`
	MaxUses   int      `json:"max_uses"`
	Question  string   `json:"question,omitempty"`
	Files     []string `json:"files,omitempty"`
}

// AdvisorReductionInfo records optional advisor context-reduction diagnostics.
type AdvisorReductionInfo struct {
	Strategy     string   `json:"strategy,omitempty"`
	Estimator    string   `json:"estimator,omitempty"`
	BeforeTokens int      `json:"before_tokens,omitempty"`
	AfterTokens  int      `json:"after_tokens,omitempty"`
	Stages       []string `json:"stages,omitempty"`
}

// AdvisorCompleteEvent records a completed advisor call.
type AdvisorCompleteEvent struct {
	Model             string `json:"model,omitempty"`
	UseNumber         int    `json:"use_number"`
	MaxUses           int    `json:"max_uses"`
	Note              string `json:"note,omitempty"`
	Error             string `json:"error,omitempty"`
	Truncated         bool   `json:"truncated,omitempty"`
	CacheReadTokens   int    `json:"cache_read_tokens,omitempty"`
	CacheCreateTokens int    `json:"cache_create_tokens,omitempty"`
	InputTokens       int    `json:"input_tokens,omitempty"`
	// CacheReportedInputTokens is the prompt-side input total of the advisor
	// calls whose provider reported cache data. Zero means none did.
	CacheReportedInputTokens int                   `json:"cache_reported_input_tokens,omitempty"`
	TokenCount               int                   `json:"token_count,omitempty"`
	Reduction                *AdvisorReductionInfo `json:"reduction,omitempty"`
}

// AdvisorBudgetExhaustedEvent records a skipped advisor call after the per-run
// budget was exhausted.
type AdvisorBudgetExhaustedEvent struct {
	Model    string   `json:"model,omitempty"`
	Used     int      `json:"used"`
	MaxUses  int      `json:"max_uses"`
	Message  string   `json:"message,omitempty"`
	Question string   `json:"question,omitempty"`
	Files    []string `json:"files,omitempty"`
}

// NewAdvisorStartedEvent creates an advisor_started event.
func NewAdvisorStartedEvent(model string, useNumber, maxUses int, question string, files []string) Event {
	return newEvent(EventTypeAdvisorStarted, AdvisorStartedEvent{
		Model:     strings.TrimSpace(model),
		UseNumber: useNumber,
		MaxUses:   maxUses,
		Question:  strings.TrimSpace(question),
		Files:     append([]string(nil), files...),
	})
}

// AdvisorCompleteParams holds the arguments for NewAdvisorCompleteEvent.
type AdvisorCompleteParams struct {
	Model             string
	UseNumber         int
	MaxUses           int
	Note              string
	Truncated         bool
	Err               error
	CacheReadTokens   int
	CacheCreateTokens int
	InputTokens       int
	// CacheReportedInputTokens is the prompt-side input total of the calls whose
	// provider reported cache data; zero means none reported.
	CacheReportedInputTokens int
	TokenCount               int
	Reduction                *AdvisorReductionInfo
}

// NewAdvisorCompleteEvent creates an advisor_complete event.
func NewAdvisorCompleteEvent(p AdvisorCompleteParams) Event {
	payload := AdvisorCompleteEvent{
		Model:                    strings.TrimSpace(p.Model),
		UseNumber:                p.UseNumber,
		MaxUses:                  p.MaxUses,
		Note:                     strings.TrimSpace(p.Note),
		Truncated:                p.Truncated,
		CacheReadTokens:          p.CacheReadTokens,
		CacheCreateTokens:        p.CacheCreateTokens,
		InputTokens:              p.InputTokens,
		CacheReportedInputTokens: p.CacheReportedInputTokens,
		TokenCount:               p.TokenCount,
		Reduction:                cloneAdvisorReductionInfo(p.Reduction),
	}
	if p.Err != nil {
		payload.Error = p.Err.Error()
	}
	return newEvent(EventTypeAdvisorComplete, payload)
}

func cloneAdvisorReductionInfo(info *AdvisorReductionInfo) *AdvisorReductionInfo {
	if info == nil {
		return nil
	}
	cloned := *info
	cloned.Stages = append([]string(nil), info.Stages...)
	return &cloned
}

// AdvisorPendingInvestigationsEvent records an advisor call refused because
// investigation sub-agents were still pending. It carries display labels only:
// the steering message and requested files are never included.
type AdvisorPendingInvestigationsEvent struct {
	Pending []string `json:"pending,omitempty"`
}

const (
	// maxAdvisorPendingLabels bounds how many labels one event carries.
	maxAdvisorPendingLabels = 8
	// maxAdvisorPendingLabelLen bounds one label in characters.
	maxAdvisorPendingLabelLen = 120
)

// NewAdvisorPendingInvestigationsEvent creates an
// advisor_pending_investigations event. Labels are trimmed, empty labels are
// dropped, and the list is bounded so a replayed or malformed result cannot
// grow the event.
func NewAdvisorPendingInvestigationsEvent(labels []string) Event {
	return newEvent(EventTypeAdvisorPendingInvestigations, AdvisorPendingInvestigationsEvent{
		Pending: normalizeAdvisorPendingLabels(labels),
	})
}

func normalizeAdvisorPendingLabels(labels []string) []string {
	normalized := make([]string, 0, min(len(labels), maxAdvisorPendingLabels))
	for _, label := range labels {
		label = strings.TrimSpace(label)
		if label == "" {
			continue
		}
		normalized = append(normalized, TruncateWithEllipsis(label, maxAdvisorPendingLabelLen))
		if len(normalized) == maxAdvisorPendingLabels {
			break
		}
	}
	if len(normalized) == 0 {
		return nil
	}
	return normalized
}

// NewAdvisorBudgetExhaustedEvent creates an advisor_budget_exhausted event.
func NewAdvisorBudgetExhaustedEvent(model string, used, maxUses int, message, question string, files []string) Event {
	return newEvent(EventTypeAdvisorBudgetExhausted, AdvisorBudgetExhaustedEvent{
		Model:    strings.TrimSpace(model),
		Used:     used,
		MaxUses:  maxUses,
		Message:  strings.TrimSpace(message),
		Question: strings.TrimSpace(question),
		Files:    append([]string(nil), files...),
	})
}
