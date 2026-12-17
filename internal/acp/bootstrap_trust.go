package acp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/oauth"
)

const trustToolCallID = "steiner-trust"

var (
	trustAllowOnceOption   = sdk.PermissionOptionId(permissionOptionAllowOnceID)
	trustAllowAlwaysOption = sdk.PermissionOptionId(permissionOptionAlwaysAllowID)
	trustRejectOption      = sdk.PermissionOptionId("reject_once")

	urlUserinfoPattern = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/\s@]+)@`)
	urlQueryPattern    = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://[^?#[:space:]]+)[?#][^[:space:]\x60'",)\]}]+`)
	bearerTokenPattern = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	prefixedKeyPattern = regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{8,}`)
	jwtTokenPattern    = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.eyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]{8,}\b`)
)

// resolveBootstrapTrust resolves project config trust before the first prompt
// builds a session host. It inspects the project layer anchored to the
// descriptor cwd and returns ProjectTrustTrusted without prompting when there
// is no project config, the root is already trusted, or opts.TrustProcessWide
// is set.
//
// Otherwise it asks the client through RequestPermission. Only the Always
// trust choice calls config.TrustProject; Trust for this session returns
// ProjectTrustTrusted without persisting, and Don't trust, a cancelled
// outcome, or an unrecognized response return ProjectTrustIgnore after
// emitting a plain agent-message notice. The returned trust is
// ProjectTrustIgnore on every error.
//
// ctx is the initiating prompt's trust context: it preserves request values and
// is canceled by initiator cancellation, session/cancel, or descriptor close.
// A non-nil error is infrastructure failure or caller cancellation, never a
// user rejection. Cancellation wraps context.Cause(ctx), so a host can check
// errors.Is(err, context.Canceled) or context.DeadlineExceeded and skip
// starting a turn for a cancelled caller; other errors are infrastructure
// failures.
func resolveBootstrapTrust(ctx context.Context, sess *acpSession, opts ServerOptions, client clientConn) (config.ProjectTrust, error) {
	if err := contextCauseError(ctx, "resolve project trust"); err != nil {
		return config.ProjectTrustIgnore, err
	}
	if opts.TrustProcessWide {
		return config.ProjectTrustTrusted, nil
	}
	inspection, err := config.InspectProject(opts.inspectOptions(sess.cwd))
	if err != nil {
		return config.ProjectTrustIgnore, fmt.Errorf("inspect project config: %w", err)
	}
	if err := contextCauseError(ctx, "resolve project trust"); err != nil {
		return config.ProjectTrustIgnore, err
	}
	if inspection.ConfigPath == "" || inspection.Trusted {
		return config.ProjectTrustTrusted, nil
	}

	resp, err := client.RequestPermission(ctx, trustPermissionRequest(sess.id, inspection))
	if err != nil {
		return config.ProjectTrustIgnore, clientCallError(ctx, "request project trust permission", err)
	}
	if err := contextCauseError(ctx, "request project trust permission"); err != nil {
		return config.ProjectTrustIgnore, err
	}
	switch selected := resp.Outcome.Selected; {
	case selected != nil && selected.OptionId == trustAllowOnceOption:
		return config.ProjectTrustTrusted, nil
	case selected != nil && selected.OptionId == trustAllowAlwaysOption:
		if err := config.TrustProject(opts.inspectOptions(sess.cwd), inspection.ProjectRoot, time.Now()); err != nil {
			return config.ProjectTrustIgnore, fmt.Errorf("trust project: %w", err)
		}
		return config.ProjectTrustTrusted, nil
	default:
		return declineBootstrapTrust(ctx, sess, client, inspection.ProjectRoot)
	}
}

func declineBootstrapTrust(ctx context.Context, sess *acpSession, client clientConn, root string) (config.ProjectTrust, error) {
	notice := fmt.Sprintf("Project configuration for %s was not trusted, so it is ignored for this session. Trust the project from the editor or run steiner interactively in it to enable its config.", root)
	if err := client.SessionUpdate(ctx, sdk.SessionNotification{
		SessionId: sdk.SessionId(sess.id),
		Update:    sdk.UpdateAgentMessageText(notice),
	}); err != nil {
		return config.ProjectTrustIgnore, clientCallError(ctx, "emit project trust notice", err)
	}
	if err := contextCauseError(ctx, "emit project trust notice"); err != nil {
		return config.ProjectTrustIgnore, err
	}
	return config.ProjectTrustIgnore, nil
}

func contextCauseError(ctx context.Context, action string) error {
	cause := context.Cause(ctx)
	if cause == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", action, cause)
}

func clientCallError(ctx context.Context, action string, err error) error {
	if ctxErr := contextCauseError(ctx, action); ctxErr != nil {
		return ctxErr
	}
	return fmt.Errorf("%s: %w", action, err)
}

func trustPermissionRequest(sessionID string, inspection config.ProjectInspection) sdk.RequestPermissionRequest {
	return sdk.RequestPermissionRequest{
		SessionId: sdk.SessionId(sessionID),
		ToolCall: sdk.ToolCallUpdate{
			ToolCallId: sdk.ToolCallId(trustToolCallID),
			Title:      sdk.Ptr("Trust project configuration for " + redactCredentials(inspection.ProjectRoot)),
			Kind:       sdk.Ptr(sdk.ToolKindOther),
			Content: []sdk.ToolCallContent{{
				Content: &sdk.ToolCallContentContent{
					Type:    "content",
					Content: sdk.TextBlock(trustChangesMarkdown(inspection)),
				},
			}},
		},
		Options: []sdk.PermissionOption{
			{OptionId: trustAllowOnceOption, Name: "Trust for this session", Kind: sdk.PermissionOptionKindAllowOnce},
			{OptionId: trustAllowAlwaysOption, Name: "Always trust", Kind: sdk.PermissionOptionKindAllowAlways},
			{OptionId: trustRejectOption, Name: "Don't trust", Kind: sdk.PermissionOptionKindRejectOnce},
		},
	}
}

func trustChangesMarkdown(inspection config.ProjectInspection) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Project config: %s\n\n", redactCredentials(inspection.ConfigPath))
	switch {
	case inspection.ParseError != "":
		fmt.Fprintf(&b, "- The project config could not be parsed: %s\n", redactCredentials(inspection.ParseError))
	case len(inspection.Changes) == 0:
		b.WriteString("- The project config does not change any settings.\n")
	default:
		for _, change := range inspection.Changes {
			before := redactCredentials(change.Before)
			after := redactCredentials(change.After)
			if credentialFieldPath(change.Path) {
				// Both sides can hold a credential, so report only that each is set.
				if before != "" && before != "(unset)" {
					before = "(set)"
				}
				after = "(set)"
			}
			security := ""
			if change.Security {
				security = " (security-relevant)"
			}
			fmt.Fprintf(&b, "- `%s`: `%s` to `%s`%s\n", change.Path, before, after, security)
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// credentialFieldPath reports whether a rendered dotted field path can hold a
// credential value. It errs toward masking a value rather than leaking one.
func credentialFieldPath(path string) bool {
	if strings.HasSuffix(path, ".api_key") || strings.HasSuffix(path, "_api_key") {
		return true
	}
	for _, segment := range strings.Split(path, ".") {
		if segment == "headers" || segment == "env" {
			return true
		}
	}
	return false
}

// redactCredentials removes common credential shapes from text shown to a
// client: URL userinfo, bearer or basic tokens, sk- prefixed keys, and
// JWT-shaped tokens beginning with eyJ. Dotted config paths are not JWTs.
func redactCredentials(text string) string {
	text = urlUserinfoPattern.ReplaceAllString(text, "${1}[redacted]@")
	text = urlQueryPattern.ReplaceAllString(text, "${1}?[redacted]")
	text = bearerTokenPattern.ReplaceAllString(text, "${1} [redacted]")
	text = prefixedKeyPattern.ReplaceAllString(text, "[redacted]")
	return jwtTokenPattern.ReplaceAllString(text, "[redacted]")
}

// bootstrapRPCError maps a first-prompt bootstrap failure to the error a
// client sees. A missing OAuth token becomes -32000 Authentication required so
// the client can start authorization; context cancellation passes through for
// the SDK's cancelled error; every other failure becomes an internal error
// whose message keeps actionable provider and field names with credential
// material redacted.
func bootstrapRPCError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if errors.Is(err, oauth.ErrNoToken) {
		return sdk.NewAuthRequired(map[string]any{"error": "authentication required"})
	}
	return sdk.NewInternalError(map[string]any{"error": redactCredentials(err.Error())})
}
