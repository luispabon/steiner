package oneshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// tryFailureReport attempts to generate a failure report on error. It is
// best-effort: report generation and manifest persistence failures surface as
// phase indicators and are not returned, so the original run failure stays
// primary.
func (o *Orchestrator) tryFailureReport(ctx context.Context, store *ManifestStore, manifest *Manifest) {
	if manifest == nil || strings.TrimSpace(manifest.RunID) == "" {
		return
	}
	// The final report is already on disk, so a later closeout or persistence
	// failure must not overwrite it with a failure report.
	if manifest.ReportState == reportStateWritten {
		return
	}
	outcome := ReviewOutcome{
		Passed:        false,
		Attempted:     string(manifest.CurrentPhase),
		SandboxStatus: o.deps.SandboxStatus,
		SandboxDetail: o.deps.SandboxDetail,
	}
	report, err := GenerateFinalReport(ctx, *manifest, outcome)
	if err != nil {
		// Best-effort: keep the original run error and surface the report
		// failure only as an indicator.
		emitPhaseIndicator(o.deps.Events, manifest.RunID, "", phaseIndicatorBoundary, fmt.Sprintf("generate failure report: %v", err))
		return
	}
	manifest.ReportPath = report.ReportPath
	if store != nil {
		if err := store.Write(*manifest); err != nil {
			// Best-effort: the report file is already on disk, so a manifest
			// write failure is only indicated and not returned.
			emitPhaseIndicator(o.deps.Events, manifest.RunID, "", phaseIndicatorBoundary, fmt.Sprintf("write manifest with failure report: %v", err))
		}
	}
}

// closeoutOutcomeUnknown reports whether an external closeout may have run
// without a recorded result. Legacy manifests with no marker cannot prove it
// did not run.
func closeoutOutcomeUnknown(manifest Manifest) bool {
	if manifest.CloseoutIntent == closeoutIntentPending {
		return true
	}
	// A persisted unknown state outranks the version marker: a versioned run
	// records it when a manual-required finalization aborts, and the status must
	// survive later attempts.
	if manifest.CloseoutState == closeoutStateUnknown {
		return true
	}
	if manifest.FinalizationVersion > 0 {
		return false
	}
	return manifest.CloseoutState == "" || manifest.CloseoutState == closeoutStateFailed
}

// finalizeRun generates the final report and runs closeout for a successful run.
//
// Progress is persisted before each external effect: the written report is
// always on disk before closeout runs, and a closeout that can reach a provider
// runner records its intent first, so an interrupted or failed finalization is
// never retried blindly.
func (o *Orchestrator) finalizeRun(ctx context.Context, store *ManifestStore, manifest *Manifest, planningPath string) error {
	if manifest == nil || strings.TrimSpace(manifest.RunID) == "" {
		return nil
	}
	// Decide before upgrading the version fields: writing them records that the
	// outcome of an earlier closeout is unknown.
	manualRequired := closeoutOutcomeUnknown(*manifest)

	outcome := ReviewOutcome{
		Passed:        manifest.PhaseStatuses[PhaseReview] == PhaseStatusDone,
		Summary:       "review phase completed",
		SandboxStatus: o.deps.SandboxStatus,
		SandboxDetail: o.deps.SandboxDetail,
	}
	if !outcome.Passed {
		outcome.Attempted = string(manifest.CurrentPhase)
	}

	report, err := GenerateFinalReport(ctx, *manifest, outcome)
	if err != nil {
		emitPhaseIndicator(o.deps.Events, manifest.RunID, "", phaseIndicatorBoundary, fmt.Sprintf("generate report: %v", err))
		return fmt.Errorf("generate final report: %w", err)
	}
	if err := o.persistFinalizationIntent(store, manifest, report, manualRequired); err != nil {
		return err
	}
	// Invariant: after this write every run is in one of three states, none of
	// which looks settled while an external request is possible. An ambiguous
	// run carries the unknown marker (with any pending intent preserved); a run
	// whose closeout can reach a provider runner carries a pending intent; a run
	// whose closeout is provably skipped (no auto_pr or no completed report)
	// records no intent and leaves any existing closeout state unchanged, which
	// is safe because no external request was possible. A crash after this write
	// but before Closeout leaves the intent pending, so an operator resolves the
	// run manually even though no request may exist. A crash before the write
	// leaves the previous report state, and the next finalization re-derives the
	// same posture. Over-reporting is the intended conservative direction.

	if manualRequired {
		emitPhaseIndicator(o.deps.Events, manifest.RunID, "", phaseIndicatorBoundary, "closeout outcome unknown; manual resolution required")
		return fmt.Errorf("closeout outcome for run %s is unknown; record it or authorize a retry with steiner oneshot --resolve", manifest.RunID)
	}

	overview, review := readCloseoutArtifacts(planningPath)
	input := CloseoutInput{
		Manifest: *manifest,
		Report:   report,
		Overview: overview,
		Review:   review,
	}
	result, closeoutErr := Closeout(ctx, o.deps.Config, input)
	if closeoutErr != nil {
		emitPhaseIndicator(o.deps.Events, manifest.RunID, "", phaseIndicatorBoundary, fmt.Sprintf("closeout: %v", closeoutErr))
		// The intent stays pending: closeout may have created the PR/MR before
		// failing, so only an operator can resolve this run.
		manifest.CloseoutState = closeoutStateUnknown
		manifest.CloseoutNote = closeoutErr.Error()
		closeoutFailure := fmt.Errorf("closeout run %s: %w", manifest.RunID, closeoutErr)
		if err := store.Write(*manifest); err != nil {
			emitPhaseIndicator(o.deps.Events, manifest.RunID, "", phaseIndicatorBoundary, fmt.Sprintf("persist unknown closeout state: %v", err))
			return errors.Join(closeoutFailure, fmt.Errorf("persist unknown closeout state: %w", err))
		}
		return closeoutFailure
	}

	manifest.CloseoutURL = result.URL
	manifest.CloseoutProvider = result.Provider
	manifest.CloseoutState = result.State
	manifest.CloseoutNote = result.Note
	manifest.CloseoutIntent = ""
	if err := store.Write(*manifest); err != nil {
		emitPhaseIndicator(o.deps.Events, manifest.RunID, "", phaseIndicatorBoundary, fmt.Sprintf("persist closeout result: %v", err))
		return fmt.Errorf("persist closeout result: %w", err)
	}
	return nil
}

// persistFinalizationIntent writes the written report state and the closeout
// posture in a single manifest write before any external effect.
func (o *Orchestrator) persistFinalizationIntent(store *ManifestStore, manifest *Manifest, report FinalReport, manualRequired bool) error {
	// Decide whether closeout can reach a provider runner before persisting:
	// the intent belongs in the same write as the report state, so a crash
	// cannot leave a versioned manifest that looks settled while an external
	// request is still possible.
	attemptsExternal, _ := closeoutExternalAttempt(o.deps.Config, report)

	manifest.ReportPath = report.ReportPath
	manifest.ReportState = reportStateWritten
	manifest.FinalizationVersion = finalizationVersion
	// Every branch records its closeout posture in this single write: an
	// ambiguous run persists the unknown marker, a run that can reach a provider
	// runner persists a pending intent, and a run whose closeout is provably
	// skipped records no intent and leaves any existing closeout state
	// unchanged. A versioned manifest can therefore never look settled while a
	// closeout may have run.
	if manualRequired {
		// A pre-existing pending intent is itself why the run is ambiguous, so it
		// is preserved rather than cleared.
		manifest.CloseoutState = closeoutStateUnknown
		manifest.CloseoutNote = "closeout outcome unknown; manual resolution required"
	} else if attemptsExternal {
		manifest.CloseoutIntent = closeoutIntentPending
	}
	if err := store.Write(*manifest); err != nil {
		emitPhaseIndicator(o.deps.Events, manifest.RunID, "", phaseIndicatorBoundary, fmt.Sprintf("persist report state: %v", err))
		return fmt.Errorf("persist report state: %w", err)
	}
	return nil
}

// readCloseoutArtifacts loads the planning documents closeout embeds. A
// missing file yields an empty string.
func readCloseoutArtifacts(planningPath string) (overview, review string) {
	if data, readErr := os.ReadFile(filepath.Join(planningPath, "overview.md")); readErr == nil {
		overview = string(data)
	}
	if data, readErr := os.ReadFile(filepath.Join(planningPath, "review.md")); readErr == nil {
		review = string(data)
	}
	return overview, review
}
