package config

import (
	"fmt"
	"strings"
)

// TrustProjectConfigEnv is the environment escape hatch that trusts the
// current project's config for this run without prompting, mirroring
// --trust-project-config.
const TrustProjectConfigEnv = "STEINER_TRUST_PROJECT_CONFIG"

// Project trust sources reported in TrustDecision.Source and cliFlags.trustSource.
const (
	// TrustSourceStored is trust recorded in the trust store.
	TrustSourceStored = "stored"
	// TrustSourceFlag is --trust-project-config for this run.
	TrustSourceFlag = "flag"
	// TrustSourceEnv is the environment escape hatch for this run.
	TrustSourceEnv = "env"
	// TrustSourceAlways is the dialog's permanent trust choice.
	TrustSourceAlways = "always"
	// TrustSourceSession is the dialog's session-only trust choice.
	TrustSourceSession = "session"
)

// EnvTruthy reports whether v is a truthy environment-variable value.
func EnvTruthy(v string) bool {
	return v == "1" || strings.EqualFold(v, "true")
}

// TrustResolutionOptions are the caller inputs used to resolve project trust.
type TrustResolutionOptions struct {
	// TrustFlag is --trust-project-config.
	TrustFlag bool
	// EnvValue is the raw STEINER_TRUST_PROJECT_CONFIG value.
	EnvValue string
	// Interactive reports that the trust dialog may run.
	Interactive bool
}

// TrustDecision is the resolved project trust outcome.
type TrustDecision struct {
	// Source is one of the TrustSource constants. It is empty when NeedsDialog
	// is set, because the dialog has not answered yet.
	Source string
	// Persist records the project in the trust store.
	Persist bool
	// NeedsDialog runs the trust dialog before trust is resolved.
	NeedsDialog bool
}

// ResolveTrustDecision applies the project trust precedence: stored trust,
// --trust-project-config, STEINER_TRUST_PROJECT_CONFIG, the trust dialog when
// Interactive is set, then an error naming both escape hatches. Dialog answers
// are mapped to a decision by the caller.
func ResolveTrustDecision(insp ProjectInspection, opts TrustResolutionOptions) (TrustDecision, error) {
	switch {
	case insp.Trusted:
		return TrustDecision{Source: TrustSourceStored}, nil
	case opts.TrustFlag:
		return TrustDecision{Source: TrustSourceFlag}, nil
	case EnvTruthy(opts.EnvValue):
		return TrustDecision{Source: TrustSourceEnv}, nil
	case opts.Interactive:
		return TrustDecision{NeedsDialog: true}, nil
	default:
		return TrustDecision{}, fmt.Errorf("project %s is not trusted; run steiner interactively in it once to trust it, or pass --trust-project-config / set %s=1 for this run", insp.ProjectRoot, TrustProjectConfigEnv)
	}
}
