package output

// ContextDiagnosticKind returns the logical diagnostic kind for typed or legacy
// context diagnostic payloads.
func ContextDiagnosticKind(payload any) string {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return ""
	}
	return diag.toLegacyContextDiagnostics().Kind
}

// ContextDiagnosticSeverity returns the severity string for typed or legacy
// context diagnostic payloads.
func ContextDiagnosticSeverity(payload any) string {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return ""
	}
	return diag.toLegacyContextDiagnostics().Severity
}

// ContextDiagnosticNotes returns a copied notes slice for typed or legacy
// context diagnostic payloads.
func ContextDiagnosticNotes(payload any) []string {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return nil
	}
	return append([]string(nil), diag.toLegacyContextDiagnostics().Notes...)
}

// ContextDiagnosticReason returns the reason field for typed or legacy context
// diagnostic payloads.
func ContextDiagnosticReason(payload any) string {
	diag, ok := payload.(contextDiagnosticPayload)
	if !ok {
		return ""
	}
	return diag.toLegacyContextDiagnostics().Reason
}
