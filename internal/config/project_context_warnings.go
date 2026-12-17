package config

// ProjectContextWarnings returns the user-facing warnings for deprecated
// project_context config keys, empty when none apply.
func ProjectContextWarnings(cfg Config) []string {
	if cfg.ProjectContext.MaxTokens == 0 {
		return nil
	}
	return []string{"project_context.max_tokens is deprecated; use max_bytes (converted as max_tokens x 4)"}
}
