package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/tui"
)

func modelEntriesFromChoices(choices []modelcatalog.ModelChoice) []tui.ModelEntry {
	entries := make([]tui.ModelEntry, 0, len(choices))
	for _, choice := range choices {
		entries = append(entries, tui.ModelEntry{
			Ref:              choice.Ref,
			Display:          choice.Display,
			SupportedEfforts: append([]string(nil), choice.SupportedEfforts...),
			Current:          choice.Current,
		})
	}
	return entries
}

func modelPopularityRecorder(store *modelcatalog.Store) func(string, string) error {
	if store == nil {
		return nil
	}
	return store.Record
}

// startupModelSelection returns the model reference and source captured before
// a resume restore: the reference active at process start and where it came
// from (--model, STEINER_MODEL, or the profile default).
func startupModelSelection(rt cliRuntime) (string, string) {
	ref := config.SelectedModelRef(rt.cfg.Models.Effective)
	source := rt.startupModelSource
	if source == "" {
		source = interactive.ModelSourceProfile
	}
	return ref, source
}

// invalidExplicitModelWarnings reports --model or STEINER_MODEL values that
// were silently ignored because they are not a configured alias or
// provider/model reference.
func invalidExplicitModelWarnings(cfg config.Config, flags *cliFlags) []string {
	var warnings []string
	if flags != nil {
		if model := strings.TrimSpace(flags.model); model != "" && !config.IsValidModelReference(&cfg, model) {
			warnings = append(warnings, fmt.Sprintf("--model %q is not a configured model alias or provider/model reference; ignored", model))
		}
	}
	if model := strings.TrimSpace(os.Getenv("STEINER_MODEL")); model != "" && !config.IsValidModelReference(&cfg, model) {
		warnings = append(warnings, fmt.Sprintf("STEINER_MODEL=%q is not a configured model alias or provider/model reference; ignored", model))
	}
	return warnings
}
