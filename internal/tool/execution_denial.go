package tool

import (
	"context"
	"runtime"
	"strings"
)

// isSandboxDenial reports whether output contains sandbox denial signals for
// goos. Windows access checks report a Win32 error string instead of errno
// text, so "Access is denied" only counts there.
func isSandboxDenial(goos, output string) bool {
	if strings.Contains(output, "Permission denied") ||
		strings.Contains(output, "Operation not permitted") {
		return true
	}
	return goos == "windows" && strings.Contains(output, "Access is denied")
}

// sandboxDenialGuidanceOnly reports whether goos must answer a sandbox denial
// with the guidance text only. An active Windows sandbox never reruns a denied
// call unsandboxed, so it does not offer the approval-gated rerun.
func sandboxDenialGuidanceOnly(goos string) bool {
	return goos == "windows"
}

// sandboxDenialGuidanceMessage returns the guidance appended for goos. A
// Windows sandbox takes the host_mounts list, so the Windows text names it;
// the Linux text is unchanged.
func sandboxDenialGuidanceMessage(goos string) string {
	if sandboxDenialGuidanceOnly(goos) {
		return "\nAdd a sandbox.host_mounts entry in .steiner/config.yaml or re-run with --unsafe"
	}
	return "\nAdd a sandbox.host_mount in .steiner/config.yaml or re-run with --unsafe"
}

// isSSHConfigOwnershipDenial reports whether OpenSSH rejected a config file
// because the ownership or permissions were not acceptable.
func isSSHConfigOwnershipDenial(output string) bool {
	return strings.Contains(output, "Bad owner or permissions on ")
}

// extractDeniedPath attempts to extract a file path from sandbox denial output.
// Returns empty string if no path can be identified.
func extractDeniedPath(output string) string {
	for _, line := range strings.Split(output, "\n") {
		if strings.Contains(line, "Permission denied") || strings.Contains(line, "Operation not permitted") {
			// Heuristic: look for a word that looks like an absolute path.
			for _, word := range strings.Fields(line) {
				word = strings.TrimRight(word, ":,.")
				if strings.HasPrefix(word, "/") {
					return word
				}
			}
		}
	}
	return ""
}

// denialHandlingEnabled reports whether a bash handler result should be checked
// for a sandbox denial. Sandboxing must be active, and either an approver can
// gate the rerun or the platform answers with guidance only.
func (e *Executor) denialHandlingEnabled(goos string) bool {
	return e.sandbox.Enabled() && (e.approver != nil || sandboxDenialGuidanceOnly(goos))
}

// handleBashDenial checks whether a bash handler result represents a sandbox
// denial and, if so, applies the platform's recovery. Returns the (possibly
// updated) result.
func (e *Executor) handleBashDenial(ctx context.Context, ec *executionContext, result any) (any, error) {
	return e.handleBashDenialForOS(ctx, ec, result, runtime.GOOS)
}

// handleBashDenialForOS is handleBashDenial with the platform injected so tests
// can cover both OS choices.
func (e *Executor) handleBashDenialForOS(ctx context.Context, ec *executionContext, result any, goos string) (any, error) {
	br, ok := result.(BashDenialResult)
	if !ok || br.BashExitCode() == 0 {
		return result, nil
	}

	// A timed-out or cancelled run kept only partial output. Its denial-like
	// lines may precede the command that was actually cut short, so prompting
	// to retry would replay a command the user already stopped.
	if br.BashTimedOut() || ctx.Err() != nil {
		return result, nil
	}

	output := br.BashOutput()
	var params sandboxDenialParams
	switch {
	case isSandboxDenial(goos, output):
		params = sandboxDenialParams{
			Output:            output,
			Reason:            "command blocked by sandbox",
			GrantInstructions: "Add a sandbox.host_mount in .steiner/config.yaml or re-run with --unsafe",
			DenialMessage:     sandboxDenialGuidanceMessage(goos),
		}
	case isSSHConfigOwnershipDenial(output):
		// The SSH ownership rejection is stderr-based too, so Windows answers it
		// with guidance only, like any other denial.
		params = sandboxDenialParams{
			Output:            output,
			Reason:            "SSH config rejected inside sandbox",
			GrantInstructions: "Re-run outside the sandbox with --unsafe",
			DenialMessage:     "\nSSH failed because OpenSSH rejected config ownership inside the sandbox.\nThe command was not rerun outside the sandbox.",
		}
	default:
		return result, nil
	}

	if sandboxDenialGuidanceOnly(goos) {
		return appendSandboxDenialGuidance(br, params), nil
	}
	return e.handleSandboxDenial(ctx, ec, br, params)
}

// sandboxDenialParams holds the localized guidance shown to the user when a
// bash command is denied by the sandbox and re-execution requires approval.
type sandboxDenialParams struct {
	Output            string
	Reason            string
	GrantInstructions string
	DenialMessage     string
}

// appendSandboxDenialGuidance appends the localized denial guidance to br and
// returns it otherwise unchanged. It is the shared no-rerun path.
func appendSandboxDenialGuidance(br BashDenialResult, params sandboxDenialParams) BashDenialResult {
	br.AppendOutput(params.DenialMessage)
	return br
}

func (e *Executor) handleSandboxDenial(ctx context.Context, ec *executionContext, br BashDenialResult, params sandboxDenialParams) (any, error) {
	policy, ok := ctx.Value(EffectivePolicyKey{}).(*PathPolicy)
	if !ok || policy == nil {
		policy = &e.pathPolicy
	}
	req := ApprovalRequest{
		Tool:              ec.Def,
		CallID:            ec.CallID,
		Input:             ec.NormalizedInput,
		Kind:              ApprovalKindPath,
		Reason:            params.Reason,
		GrantInstructions: params.GrantInstructions,
		// Approving reruns the whole command outside the sandbox with host
		// access, so the grant is one-time: it is neither answered from a
		// cached session grant nor cached for later calls.
		NoPersist: true,
		Response:  make(chan ApprovalResponse, 1),
		Path: &PathApprovalDetails{
			WorkDir:    policy.Root(),
			Preview:    buildApprovalPreview(ec.Def.Name, ec.NormalizedInput, *policy),
			DeniedPath: extractDeniedPath(params.Output),
		},
	}
	if approvalErr := e.approver.RequestApproval(ctx, req); approvalErr == nil {
		resp := <-req.Response
		if resp.Allow {
			// Retrying escapes the sandbox by default. A child forced read-only
			// (BashReadOnlyProjectKey) must not be able to reach an unsandboxed
			// retry via this approval escape hatch, so it keeps its read-only
			// wrapper instead of falling back to Unsandboxed{}.
			retry := ResolvedSandbox{Wrapper: Unsandboxed{}}
			if readOnlyProjectFor(ctx) {
				retry = ResolvedSandbox{Wrapper: e.sandbox, ReadOnlyProject: true}
			}
			retryCtx := context.WithValue(ctx, SandboxWrapperKey{}, retry)
			return ec.Def.Handler(retryCtx, ec.NormalizedInput)
		}
	}
	// Denied or approval error: append the localized denial guidance and return original.
	return appendSandboxDenialGuidance(br, params), nil
}
