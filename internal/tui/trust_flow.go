package tui

import (
	"context"
	"fmt"

	"github.com/luispabon/steiner/internal/config"
)

// trustStoreResetTitle is the notice dialog title for a deleted corrupt trust
// store.
const trustStoreResetTitle = "Trusted projects reset"

// TrustFlowOptions configures RunTrustFlow.
type TrustFlowOptions struct {
	// Interactive shows the store notice as a dialog; when false the notice is
	// written to DialogIO.Out as plain text.
	Interactive bool
	// Prompt runs the trust dialog after any store notice.
	Prompt bool
}

// Test seams, replaced by trust_flow_test.go to observe presentation order.
var (
	notifyTrustStoreReset = RunNoticeDialog
	promptTrustChoice     = RunTrustDialog
)

// RunTrustFlow presents the project trust flow: the trust store notice first,
// then, when opts.Prompt is set, the trust dialog. It returns the dialog
// choice, or TrustDeny when no dialog ran. The caller owns trust persistence
// and flag assignment.
func RunTrustFlow(ctx context.Context, dio DialogIO, insp config.ProjectInspection, opts TrustFlowOptions) (TrustChoice, error) {
	if insp.StoreNotice != "" {
		if opts.Interactive {
			if err := notifyTrustStoreReset(ctx, dio, trustStoreResetTitle, insp.StoreNotice); err != nil {
				return TrustDeny, fmt.Errorf("run notice dialog: %w", err)
			}
		} else if _, err := fmt.Fprintln(dio.Out, insp.StoreNotice); err != nil {
			return TrustDeny, fmt.Errorf("write trust store notice: %w", err)
		}
	}
	if !opts.Prompt {
		return TrustDeny, nil
	}
	choice, err := promptTrustChoice(ctx, dio, insp)
	if err != nil {
		return TrustDeny, fmt.Errorf("run trust dialog: %w", err)
	}
	return choice, nil
}
