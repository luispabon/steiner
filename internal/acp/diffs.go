package acp

import (
	"context"
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/tool/builtin"
)

// diffSender is the ordered update path a diff observer needs. *updateSink
// satisfies it directly so diff updates keep their order with translated
// events; tests substitute a fake.
type diffSender interface {
	emitUpdate(update sdk.SessionUpdate)
}

var _ diffSender = (*updateSink)(nil)

// diffObserverOptions configures newDiffObserver.
type diffObserverOptions struct {
	// sender receives one tool_call_update per committed mutate call. A nil
	// sender drops updates.
	sender diffSender
}

// diffObserver turns committed mutate file changes into ACP diff tool-call
// content. It implements builtin.FileChangeObserver.
type diffObserver struct {
	sender diffSender
}

var _ builtin.FileChangeObserver = (*diffObserver)(nil)

// newDiffObserver builds a builtin.FileChangeObserver that sends committed
// mutate changes as tool_call_update diff content.
func newDiffObserver(opts diffObserverOptions) *diffObserver {
	return &diffObserver{sender: opts.sender}
}

// FilesChanged sends one tool_call_update for callID carrying a diff entry per
// text change. Changes with no text on either side are skipped and an empty
// result sends no update. The update omits status and locations so the later
// completed update from translateToolCallFinished keeps ownership of them.
func (o *diffObserver) FilesChanged(_ context.Context, callID string, changes []builtin.FileChange) {
	if o == nil || o.sender == nil || strings.TrimSpace(callID) == "" {
		return
	}
	content := make([]sdk.ToolCallContent, 0, len(changes))
	for _, change := range changes {
		diff, ok := fileChangeDiff(change)
		if !ok {
			continue
		}
		content = append(content, diff)
	}
	if len(content) == 0 {
		return
	}
	o.sender.emitUpdate(sdk.SessionUpdate{ToolCallUpdate: &sdk.SessionToolCallUpdate{
		SessionUpdate: "tool_call_update",
		ToolCallId:    sdk.ToolCallId(callID),
		Content:       content,
	}})
}

// fileChangeDiff converts one committed change into ACP diff content. Path is
// the absolute destination path for every operation, so a move diff points at
// its destination. builtin leaves OldText and NewText empty when a side is
// absent or not valid UTF-8, so a change with no text on either side (binary or
// empty files) is skipped rather than reported with invented content.
func fileChangeDiff(change builtin.FileChange) (sdk.ToolCallContent, bool) {
	path := strings.TrimSpace(change.Path)
	if path == "" || (!change.OldExists && !change.NewExists) {
		return sdk.ToolCallContent{}, false
	}
	newText := change.NewText
	if !change.NewExists {
		newText = ""
	}
	if change.OldText == "" && newText == "" {
		return sdk.ToolCallContent{}, false
	}
	if change.OldExists {
		return sdk.ToolDiffContent(path, newText, change.OldText), true
	}
	return sdk.ToolDiffContent(path, newText), true
}
