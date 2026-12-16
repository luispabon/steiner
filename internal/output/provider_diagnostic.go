package output

import (
	"fmt"
	"time"
)

// NewProviderDiagnosticEvent creates a diagnostic event emitted from provider
// retry handling and similar transport-layer concerns.
func NewProviderDiagnosticEvent(payload ProviderDiagnosticEvent) Event {
	return Event{
		Type:      EventTypeProviderDiagnostic,
		Timestamp: time.Now().UTC(),
		Payload:   payload,
	}
}

// TransportDiagnosticParams holds the arguments for
// NewTransportDiagnosticEvent.
type TransportDiagnosticParams struct {
	Model          string
	ConfiguredType string
	EffectiveType  string
	MetadataSource string
	Reason         string
}

// NewTransportDiagnosticEvent creates a diagnostic event when a model's
// effective transport differs from the configured provider type.
func NewTransportDiagnosticEvent(p TransportDiagnosticParams) Event {
	return NewProviderDiagnosticEvent(ProviderDiagnosticEvent{
		Severity:     "info",
		Kind:         ProviderDiagnosticKindTransportOverride,
		Suppressible: true,
		Message:      fmt.Sprintf("model %s uses %s transport (was %s) from %s (%s)", p.Model, p.EffectiveType, p.ConfiguredType, p.MetadataSource, p.Reason),
	})
}

func (payload ProviderDiagnosticEvent) suppressInTranscript() bool {
	return payload.Severity == "info" && payload.Suppressible && payload.Kind == ProviderDiagnosticKindTransportOverride
}
