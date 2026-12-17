package output

// suppressInTranscript reports whether a provider diagnostic is informational
// and safe to hide from user-facing transcripts.
func suppressInTranscript(payload ProviderDiagnosticEvent) bool {
	return payload.Severity == "info" && payload.Suppressible && payload.Kind == ProviderDiagnosticKindTransportOverride
}
