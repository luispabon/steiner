package config

import "strings"

// SelectedModelRef returns the model reference an orchestrator run uses: the
// active orchestrator model, falling back to the profile default. Values are
// trimmed, so a whitespace-only active model falls back to the default.
func SelectedModelRef(effective EffectiveModelAssignments) string {
	ref := strings.TrimSpace(effective.ActiveOrchestratorModel)
	if ref == "" {
		ref = strings.TrimSpace(effective.DefaultModel)
	}
	return ref
}
