package output

import "github.com/luispabon/steiner/internal/evt"

// suppressInTranscript reports whether a provider diagnostic is informational
// and safe to hide from user-facing transcripts.
func suppressInTranscript(payload evt.ProviderDiagnosticEvent) bool {
	return payload.Severity == "info" && payload.Suppressible && payload.Kind == evt.ProviderDiagnosticKindTransportOverride
}
