package lsp

import (
	"context"
	"runtime"
	"sort"
	"time"
)

// DiagResult is the result of a diagnostics query.
type DiagResult struct {
	Items         []Diagnostic
	Truncated     bool // set when results capped at MaxResults
	WindowExpired bool // set when the file's state is unknown: collection ended, by timer or cancellation, without a publication for it
	Total         int  // number of diagnostics before truncation at MaxResults
}

// Diagnostics collects server-pushed diagnostics for a file within the configured window.
// It returns immediately if the server is unavailable or exits during collection.
// An empty result is never an error — a silent/slow server yields zero items with
// WindowExpired=true and a nil error. Errors are reserved for real failures
// (server exit, context cancellation, network issues).
func (m *Manager) Diagnostics(ctx context.Context, file string) (DiagResult, error) {
	file, err := absWorkspacePath(m.workspace, file)
	if err != nil {
		return DiagResult{}, err
	}

	// Get the entry so we can lock the cycle.
	ent, sess, lease, err := m.acquireEntry(ctx, file)
	if err != nil {
		return DiagResult{}, err
	}
	defer lease.Release()

	// Now acquire the cycle lock and hold it for drain → open → collect → close.
	ent.cycleMu.Lock()
	defer ent.cycleMu.Unlock()

	return m.collectDiagnostics(ctx, ent, sess, file)
}

// collectDiagnostics holds entry.cycleMu and implements the drain-then-collect cycle.
// The caller must already hold ent.cycleMu.
func (m *Manager) collectDiagnostics(ctx context.Context, _ *entry, sess session, file string) (DiagResult, error) {
	// Drain stale notifications from a prior call so they don't leak into this result.
	// We're holding cycleMu, so no other caller can be draining concurrently.
	drainDiagnostics(sess.Diagnostics())

	var result DiagResult
	fileKey := pathCompareKey(file)

	// Open the document and collect diagnostics within the window.
	err := withDocument(ctx, sess, file, func() error {
		// Start collection timer inside withDocument (while file is open).
		// This is separate from ctx's timeout.
		windowTimer := time.NewTimer(time.Duration(m.cfg.DiagnosticsWindow.Duration()))
		defer windowTimer.Stop()

		diags := make(map[string][]Diagnostic) // by pathCompareKey

		for {
			select {
			case <-ctx.Done():
				// Context cancelled; return collected-so-far. Without a publication
				// for the requested file the collection is interrupted, not clean,
				// so mark it expired rather than claiming the file checked out.
				_, receivedPublication := diags[fileKey]
				result = flattenAndSortDiagnostics(diags, m.cfg.MaxResults, !receivedPublication, fileKey)
				return nil
			case <-windowTimer.C:
				// Window expired. Check if we received any publication for the requested file.
				// WindowExpired=true only if the server never published for this file.
				// If a publication was received (even with zero items), WindowExpired=false.
				_, receivedPublication := diags[fileKey]
				result = flattenAndSortDiagnostics(diags, m.cfg.MaxResults, !receivedPublication, fileKey)
				return nil
			case <-sess.Exited():
				// Server died; return error.
				return errServerExited
			case pub := <-sess.Diagnostics():
				// Filter: keep only diagnostics for the requested file.
				// Later publications for the same file replace earlier ones (replace-not-append).
				pubKey := pathCompareKey(pub.File)
				if pubKey == fileKey {
					diags[pubKey] = pub.Items
				}
				// Else: discard publications for other files without putting them back.
			}
		}
	})

	return result, err
}

// pathCompareKey returns the key used to match a published diagnostics file
// against the requested file. Windows drive letters are case-insensitive and
// uri.URI.FsPath lower-cases them, while path/filepath keeps the caller's
// casing, so only the drive letter is case-folded. Other path components are
// not folded, and Unix paths are returned unchanged.
func pathCompareKey(path string) string {
	return normalizeDriveCase(path, runtime.GOOS == "windows")
}

// normalizeDriveCase upper-cases an ASCII drive letter on Windows only. A UNC
// path and any path without a drive letter are returned as is.
func normalizeDriveCase(path string, windows bool) string {
	if !windows || len(path) < 2 || path[1] != ':' {
		return path
	}
	c := path[0]
	if c < 'a' || c > 'z' {
		return path
	}
	return string(c-'a'+'A') + path[1:]
}

// drainDiagnostics drains all pending notifications from the diagnostics channel
// without blocking. Used to clear stale items queued from a prior call before
// starting a new collection window.
func drainDiagnostics(diagsChan <-chan PublishedDiagnostics) {
	for {
		select {
		case <-diagsChan:
			// Consume and discard.
		default:
			// Channel is empty; stop draining.
			return
		}
	}
}

// flattenAndSortDiagnostics converts the per-file map, keyed by pathCompareKey,
// to a sorted slice for the requested key, capped at MaxResults.
func flattenAndSortDiagnostics(diags map[string][]Diagnostic, maxResults int, windowExpired bool, requestedKey string) DiagResult {
	items := diags[requestedKey]

	// Sort by (Line, Column, Severity).
	sortDiagnostics(items)

	total := len(items)
	truncated := false
	if len(items) > maxResults {
		items = items[:maxResults]
		truncated = true
	}

	return DiagResult{
		Items:         items,
		Truncated:     truncated,
		WindowExpired: windowExpired,
		Total:         total,
	}
}

// sortDiagnostics sorts diagnostics deterministically by (Line, Column, Severity).
// Severity is ranked: error < warning < information < hint < unknown.
func sortDiagnostics(diags []Diagnostic) {
	sort.SliceStable(diags, func(i, j int) bool {
		if diags[i].Line != diags[j].Line {
			return diags[i].Line < diags[j].Line
		}
		if diags[i].Column != diags[j].Column {
			return diags[i].Column < diags[j].Column
		}
		// Sort by severity rank.
		rankI := severityRank(diags[i].Severity)
		rankJ := severityRank(diags[j].Severity)
		return rankI < rankJ
	})
}

// severityRank returns a sort order for severity strings.
// Lower ranks sort first: error (0) < warning (1) < information (2) < hint (3) < unknown (4).
func severityRank(severity string) int {
	switch severity {
	case "error":
		return 0
	case "warning":
		return 1
	case "information":
		return 2
	case "hint":
		return 3
	default:
		return 4 // unknown or any other value
	}
}
