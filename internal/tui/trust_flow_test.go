package tui

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// stubTrustFlowSeams replaces the dialog seams for the duration of a test.
func stubTrustFlowSeams(t *testing.T, noticeErr, dialogErr error) *[]string {
	t.Helper()
	var calls []string
	oldNotice := notifyTrustStoreReset
	oldPrompt := promptTrustChoice
	t.Cleanup(func() {
		notifyTrustStoreReset = oldNotice
		promptTrustChoice = oldPrompt
	})
	notifyTrustStoreReset = func(context.Context, DialogIO, string, string) error {
		calls = append(calls, "notice")
		return noticeErr
	}
	promptTrustChoice = func(context.Context, DialogIO, config.ProjectInspection) (TrustChoice, error) {
		calls = append(calls, "dialog")
		return TrustAlways, dialogErr
	}
	return &calls
}

func TestRunTrustFlowNoticeThenDialog(t *testing.T) {
	calls := stubTrustFlowSeams(t, nil, nil)
	insp := config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}

	choice, err := RunTrustFlow(context.Background(), DialogIO{In: strings.NewReader(""), Out: &bytes.Buffer{}}, insp, TrustFlowOptions{Interactive: true, Prompt: true})
	if err != nil {
		t.Fatalf("RunTrustFlow() error = %v", err)
	}
	if choice != TrustAlways {
		t.Fatalf("choice = %v, want TrustAlways", choice)
	}
	if got := strings.Join(*calls, ","); got != "notice,dialog" {
		t.Fatalf("presentation calls = %q, want notice then dialog", got)
	}
}

func TestRunTrustFlowNonInteractiveNotice(t *testing.T) {
	calls := stubTrustFlowSeams(t, nil, nil)
	insp := config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}
	var out bytes.Buffer

	choice, err := RunTrustFlow(context.Background(), DialogIO{In: strings.NewReader(""), Out: &out}, insp, TrustFlowOptions{})
	if err != nil {
		t.Fatalf("RunTrustFlow() error = %v", err)
	}
	if choice != TrustDeny {
		t.Fatalf("choice = %v, want TrustDeny when no dialog ran", choice)
	}
	if got := out.String(); got != "trust store was corrupt and reset\n" {
		t.Fatalf("notice output = %q, want the store notice line", got)
	}
	if len(*calls) != 0 {
		t.Fatalf("dialog calls = %v, want none", *calls)
	}
}

func TestRunTrustFlowNoticeOutOverridesDialogOut(t *testing.T) {
	calls := stubTrustFlowSeams(t, nil, nil)
	insp := config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}
	var dialogOut, noticeOut bytes.Buffer

	if _, err := RunTrustFlow(context.Background(), DialogIO{In: strings.NewReader(""), Out: &dialogOut}, insp, TrustFlowOptions{NoticeOut: &noticeOut}); err != nil {
		t.Fatalf("RunTrustFlow() error = %v", err)
	}
	if got, want := noticeOut.String(), "trust store was corrupt and reset\n"; got != want {
		t.Fatalf("notice output = %q, want %q", got, want)
	}
	if dialogOut.Len() != 0 {
		t.Fatalf("dialog output = %q, want empty", dialogOut.String())
	}
	if len(*calls) != 0 {
		t.Fatalf("dialog calls = %v, want none", *calls)
	}
}

func TestRunTrustFlowInteractiveNoticeIgnoresNoticeOut(t *testing.T) {
	calls := stubTrustFlowSeams(t, nil, nil)
	insp := config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}
	var dialogOut, noticeOut bytes.Buffer

	if _, err := RunTrustFlow(context.Background(), DialogIO{In: strings.NewReader(""), Out: &dialogOut}, insp, TrustFlowOptions{Interactive: true, NoticeOut: &noticeOut}); err != nil {
		t.Fatalf("RunTrustFlow() error = %v", err)
	}
	if noticeOut.Len() != 0 || dialogOut.Len() != 0 {
		t.Fatalf("plain-text output = %q/%q, want empty for an interactive notice", noticeOut.String(), dialogOut.String())
	}
	if got := strings.Join(*calls, ","); got != "notice" {
		t.Fatalf("presentation calls = %q, want the notice dialog", got)
	}
}

func TestRunTrustFlowWithoutNoticeOrPrompt(t *testing.T) {
	calls := stubTrustFlowSeams(t, nil, nil)
	var out bytes.Buffer

	choice, err := RunTrustFlow(context.Background(), DialogIO{In: strings.NewReader(""), Out: &out}, config.ProjectInspection{ProjectRoot: "/proj"}, TrustFlowOptions{Interactive: true})
	if err != nil {
		t.Fatalf("RunTrustFlow() error = %v", err)
	}
	if choice != TrustDeny {
		t.Fatalf("choice = %v, want TrustDeny when no dialog ran", choice)
	}
	if out.Len() != 0 {
		t.Fatalf("output = %q, want empty", out.String())
	}
	if len(*calls) != 0 {
		t.Fatalf("dialog calls = %v, want none", *calls)
	}
}

func TestRunTrustFlowErrors(t *testing.T) {
	insp := config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}
	tests := []struct {
		name       string
		opts       TrustFlowOptions
		noticeErr  error
		dialogErr  error
		wantPrefix string
	}{
		{
			name:       "notice dialog failure",
			opts:       TrustFlowOptions{Interactive: true, Prompt: true},
			noticeErr:  errors.New("notice boom"),
			wantPrefix: "run notice dialog: ",
		},
		{
			name:       "trust dialog failure",
			opts:       TrustFlowOptions{Interactive: true, Prompt: true},
			dialogErr:  errors.New("dialog boom"),
			wantPrefix: "run trust dialog: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stubTrustFlowSeams(t, tt.noticeErr, tt.dialogErr)
			choice, err := RunTrustFlow(context.Background(), DialogIO{In: strings.NewReader(""), Out: &bytes.Buffer{}}, insp, tt.opts)
			if choice != TrustDeny {
				t.Fatalf("choice = %v, want TrustDeny on error", choice)
			}
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantPrefix) {
				t.Fatalf("error = %v, want prefix %q", err, tt.wantPrefix)
			}
		})
	}
}

func TestRunTrustFlowNonInteractiveNoticeWriteError(t *testing.T) {
	stubTrustFlowSeams(t, nil, nil)
	insp := config.ProjectInspection{ProjectRoot: "/proj", StoreNotice: "trust store was corrupt and reset"}

	_, err := RunTrustFlow(context.Background(), DialogIO{In: strings.NewReader(""), Out: errorWriter{}}, insp, TrustFlowOptions{})
	if err == nil || !strings.HasPrefix(err.Error(), "write trust store notice: ") {
		t.Fatalf("error = %v, want a notice write error", err)
	}
}

// errorWriter fails every write so the checked notice write path can be tested.
type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }
