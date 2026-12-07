// Package quota records provider usage quota snapshots (rate-limit windows and
// spend budgets) per account, persists them as local history, and projects
// when a window or budget is likely to run out.
//
// The package is a leaf domain package. It uses only the standard library,
// golang.org/x/sys/unix, and internal/fsatomic, and it does not import provider,
// agent, tui, or config. Callers supply fetchers and passive observations; the
// package owns merging, persistence, projections, and refresh scheduling.
package quota

import (
	"context"
	"slices"
	"strings"
	"time"
)

// Source records how a snapshot was obtained.
type Source string

const (
	// SourcePassive marks a snapshot observed from ordinary provider traffic.
	SourcePassive Source = "passive"
	// SourceFetch marks a snapshot returned by a Fetcher.
	SourceFetch Source = "fetch"
)

// Window is one rate-limit window reported for an account.
type Window struct {
	Label       string        `json:"label"`
	Duration    time.Duration `json:"duration"`
	UsedPercent float64       `json:"used_percent"`
	ResetsAt    time.Time     `json:"resets_at"`
	Status      string        `json:"status"`
}

// Budget is one spend or credit budget reported for an account.
type Budget struct {
	Label    string     `json:"label"`
	Used     float64    `json:"used"`
	Limit    *float64   `json:"limit,omitempty"`
	Currency string     `json:"currency"`
	Period   string     `json:"period"`
	ResetsAt *time.Time `json:"resets_at,omitempty"`
}

// ResetCredit is one banked rate-limit reset reported by a provider.
type ResetCredit struct {
	ResetType string    `json:"reset_type"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Snapshot is the quota state of one account observed at FetchedAt.
type Snapshot struct {
	AccountKey   string   `json:"account_key"`
	ProviderType string   `json:"provider_type"`
	Plan         string   `json:"plan"`
	Windows      []Window `json:"windows"`
	Budgets      []Budget `json:"budgets"`
	Credits      string   `json:"credits"`
	// ResetCreditsAvailable is how many banked rate-limit resets the provider
	// reports. Nil means the provider reports no count.
	ResetCreditsAvailable *int          `json:"reset_credits_available,omitempty"`
	ResetCredits          []ResetCredit `json:"reset_credits,omitempty"`
	FetchedAt             time.Time     `json:"fetched_at"`
	Source                Source        `json:"source"`
}

// FetchOptions controls one Fetcher call.
type FetchOptions struct {
	// AllowSpawn permits the fetcher to start helper processes. RefreshUsed
	// passes false; RefreshAll passes true.
	AllowSpawn bool
}

// Fetcher retrieves a fresh snapshot for one account.
type Fetcher interface {
	Fetch(context.Context, FetchOptions) (Snapshot, error)
}

// TimeoutFetcher is optionally implemented by a Fetcher that needs a longer or
// shorter fetch timeout than ServiceOptions.FetchTimeout. A non-positive value
// means the service timeout applies.
type TimeoutFetcher interface {
	FetchTimeout() time.Duration
}

// resetsAtTolerance is how far apart two ResetsAt values may be and still name
// the same reset. The Claude CLI repeats the same reset time with sub-second
// drift on every reply, and Codex derives resets_at from resets_in_seconds plus
// now, so request latency and whole-second rounding add a second or two. A
// genuine window or budget reset moves it by hours.
const resetsAtTolerance = 5 * time.Second

// sameState reports whether a and b carry the same semantic quota state.
// FetchedAt and Source are ignored. Reset times compare within resetsAtTolerance,
// and pointer fields compare by the values they point to.
func sameState(a, b Snapshot) bool {
	if a.AccountKey != b.AccountKey || a.ProviderType != b.ProviderType ||
		a.Plan != b.Plan || a.Credits != b.Credits ||
		len(a.Windows) != len(b.Windows) || len(a.Budgets) != len(b.Budgets) {
		return false
	}
	for i := range a.Windows {
		wa, wb := a.Windows[i], b.Windows[i]
		if wa.Label != wb.Label || wa.Duration != wb.Duration ||
			wa.UsedPercent != wb.UsedPercent || wa.Status != wb.Status ||
			!sameResetTime(wa.ResetsAt, wb.ResetsAt) {
			return false
		}
	}
	for i := range a.Budgets {
		if !sameBudget(a.Budgets[i], b.Budgets[i]) {
			return false
		}
	}
	return sameResetCreditState(a, b)
}

// sameResetCreditState compares the optional banked-reset count and the
// reported reset credits, including their exact expiry instants.
func sameResetCreditState(a, b Snapshot) bool {
	if !sameIntPtr(a.ResetCreditsAvailable, b.ResetCreditsAvailable) ||
		len(a.ResetCredits) != len(b.ResetCredits) {
		return false
	}
	for i := range a.ResetCredits {
		ca, cb := a.ResetCredits[i], b.ResetCredits[i]
		if ca.ResetType != cb.ResetType || !ca.ExpiresAt.Equal(cb.ExpiresAt) {
			return false
		}
	}
	return true
}

func sameBudget(a, b Budget) bool {
	return a.Label == b.Label && a.Used == b.Used &&
		a.Currency == b.Currency && a.Period == b.Period &&
		sameFloatPtr(a.Limit, b.Limit) && sameTimePtr(a.ResetsAt, b.ResetsAt)
}

func sameFloatPtr(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameIntPtr(a, b *int) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return sameResetTime(*a, *b)
}

// sameResetTime reports whether a and b name the same reset instant. Two zero
// values match, a zero value never matches a real time, and real times match
// within resetsAtTolerance.
func sameResetTime(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return a.IsZero() && b.IsZero()
	}
	return a.Sub(b).Abs() <= resetsAtTolerance
}

// UnexpiredResetCredits returns the credits that expire after now, with
// duplicate reset type and expiry pairs removed and sorted by expiry and then
// reset type. It keeps every unexpired credit; callers that display a subset cap
// the result themselves. It returns nil when none remain.
func UnexpiredResetCredits(credits []ResetCredit, now time.Time) []ResetCredit {
	seen := make(map[ResetCredit]struct{}, len(credits))
	out := make([]ResetCredit, 0, len(credits))
	for _, c := range credits {
		if c.ExpiresAt.IsZero() || !c.ExpiresAt.After(now) {
			continue
		}
		credit := ResetCredit{ResetType: c.ResetType, ExpiresAt: c.ExpiresAt.UTC()}
		if _, ok := seen[credit]; ok {
			continue
		}
		seen[credit] = struct{}{}
		out = append(out, credit)
	}
	slices.SortFunc(out, func(a, b ResetCredit) int {
		if c := a.ExpiresAt.Compare(b.ExpiresAt); c != 0 {
			return c
		}
		return strings.Compare(a.ResetType, b.ResetType)
	})
	if len(out) == 0 {
		return nil
	}
	return out
}
