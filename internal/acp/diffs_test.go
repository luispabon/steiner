package acp

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

type diffUpdateRecorder struct {
	updates []sdk.SessionUpdate
}

func (r *diffUpdateRecorder) emitUpdate(update sdk.SessionUpdate) {
	r.updates = append(r.updates, update)
}

type wantDiff struct {
	path    string
	oldText *string
	newText string
}

func assertToolCallDiffUpdate(t *testing.T, update sdk.SessionUpdate, callID string, want []wantDiff) {
	t.Helper()
	if update.ToolCallUpdate == nil {
		t.Fatalf("update = %#v, want tool_call_update", update)
	}
	got := update.ToolCallUpdate
	if got.SessionUpdate != "tool_call_update" {
		t.Errorf("sessionUpdate = %q, want tool_call_update", got.SessionUpdate)
	}
	if got.ToolCallId != sdk.ToolCallId(callID) {
		t.Errorf("toolCallId = %q, want %q", got.ToolCallId, callID)
	}
	if got.Status != nil {
		t.Errorf("status = %q, want omitted", *got.Status)
	}
	if len(got.Locations) != 0 {
		t.Errorf("locations = %#v, want none", got.Locations)
	}
	if len(got.Content) != len(want) {
		t.Fatalf("content entries = %d, want %d", len(got.Content), len(want))
	}
	for i, entry := range got.Content {
		if entry.Diff == nil {
			t.Fatalf("content[%d] = %#v, want diff", i, entry)
		}
		diff := entry.Diff
		if diff.Type != "diff" {
			t.Errorf("content[%d].type = %q, want diff", i, diff.Type)
		}
		if diff.Path != want[i].path {
			t.Errorf("content[%d].path = %q, want %q", i, diff.Path, want[i].path)
		}
		if diff.NewText != want[i].newText {
			t.Errorf("content[%d].newText = %q, want %q", i, diff.NewText, want[i].newText)
		}
		switch {
		case want[i].oldText == nil && diff.OldText != nil:
			t.Errorf("content[%d].oldText = %q, want omitted", i, *diff.OldText)
		case want[i].oldText != nil && diff.OldText == nil:
			t.Errorf("content[%d].oldText omitted, want %q", i, *want[i].oldText)
		case want[i].oldText != nil && *diff.OldText != *want[i].oldText:
			t.Errorf("content[%d].oldText = %q, want %q", i, *diff.OldText, *want[i].oldText)
		}
	}
}

func TestDiffObserverSendsDiffContent(t *testing.T) {
	tests := []struct {
		name   string
		change builtin.FileChange
		want   wantDiff
	}{
		{
			name: "create",
			change: builtin.FileChange{
				Path: "/repo/new.txt", Op: builtin.FileChangeOp("create"),
				NewText: "hello\n", NewExists: true,
			},
			want: wantDiff{path: "/repo/new.txt", newText: "hello\n"},
		},
		{
			name: "modify",
			change: builtin.FileChange{
				Path: "/repo/edit.txt", Op: builtin.FileChangeOp("modify"),
				OldText: "before\n", NewText: "after\n", OldExists: true, NewExists: true,
			},
			want: wantDiff{path: "/repo/edit.txt", oldText: sdk.Ptr("before\n"), newText: "after\n"},
		},
		{
			name: "delete",
			change: builtin.FileChange{
				Path: "/repo/old.txt", Op: builtin.FileChangeOp("delete"),
				OldText: "gone\n", OldExists: true,
			},
			want: wantDiff{path: "/repo/old.txt", oldText: sdk.Ptr("gone\n"), newText: ""},
		},
		{
			name: "delete ignores stale new text",
			change: builtin.FileChange{
				Path: "/repo/old.txt", Op: builtin.FileChangeOp("delete"),
				OldText: "gone\n", NewText: "stale\n", OldExists: true,
			},
			want: wantDiff{path: "/repo/old.txt", oldText: sdk.Ptr("gone\n"), newText: ""},
		},
		{
			name: "move reports destination with source text",
			change: builtin.FileChange{
				Path: "/repo/dst.txt", FromPath: "/repo/src.txt", Op: builtin.FileChangeOp("move"),
				OldText: "moved\n", NewText: "moved\n", OldExists: true, NewExists: true,
			},
			want: wantDiff{path: "/repo/dst.txt", oldText: sdk.Ptr("moved\n"), newText: "moved\n"},
		},
		{
			name: "modify existing empty file",
			change: builtin.FileChange{
				Path: "/repo/empty.txt", Op: builtin.FileChangeOp("modify"),
				NewText: "added\n", OldExists: true, NewExists: true,
			},
			want: wantDiff{path: "/repo/empty.txt", oldText: sdk.Ptr(""), newText: "added\n"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &diffUpdateRecorder{}
			observer := newDiffObserver(diffObserverOptions{sender: recorder})

			observer.FilesChanged(context.Background(), "call-1", []builtin.FileChange{tt.change})

			if len(recorder.updates) != 1 {
				t.Fatalf("updates = %d, want 1", len(recorder.updates))
			}
			assertToolCallDiffUpdate(t, recorder.updates[0], "call-1", []wantDiff{tt.want})
		})
	}
}

func TestDiffObserverSkipsChangesWithoutText(t *testing.T) {
	tests := []struct {
		name   string
		change builtin.FileChange
	}{
		{
			name: "binary create",
			change: builtin.FileChange{
				Path: "/repo/new.bin", Op: builtin.FileChangeOp("create"), NewExists: true,
			},
		},
		{
			name: "binary modify",
			change: builtin.FileChange{
				Path: "/repo/a.bin", Op: builtin.FileChangeOp("modify"), OldExists: true, NewExists: true,
			},
		},
		{
			name: "binary delete",
			change: builtin.FileChange{
				Path: "/repo/a.bin", Op: builtin.FileChangeOp("delete"), OldExists: true,
			},
		},
		{
			name: "binary move",
			change: builtin.FileChange{
				Path: "/repo/dst.bin", FromPath: "/repo/src.bin", Op: builtin.FileChangeOp("move"),
				OldExists: true, NewExists: true,
			},
		},
		{
			name: "binary modify flagged",
			change: builtin.FileChange{
				Path: "/repo/a.bin", Op: builtin.FileChangeOp("modify"),
				OldBinary: true, NewBinary: true, OldExists: true, NewExists: true,
			},
		},
		{
			name: "text to binary modify flagged",
			change: builtin.FileChange{
				Path: "/repo/a.bin", Op: builtin.FileChangeOp("modify"),
				OldText: "before\n", NewBinary: true, OldExists: true, NewExists: true,
			},
		},
		{
			name: "binary to text modify flagged",
			change: builtin.FileChange{
				Path: "/repo/a.bin", Op: builtin.FileChangeOp("modify"),
				OldBinary: true, NewText: "after\n", OldExists: true, NewExists: true,
			},
		},
		{
			name: "empty file create",
			change: builtin.FileChange{
				Path: "/repo/empty.txt", Op: builtin.FileChangeOp("create"), NewExists: true,
			},
		},
		{
			name: "no path",
			change: builtin.FileChange{
				Op: builtin.FileChangeOp("modify"), OldText: "a", NewText: "b", OldExists: true, NewExists: true,
			},
		},
		{
			name: "no existing side",
			change: builtin.FileChange{
				Path: "/repo/ghost.txt", Op: builtin.FileChangeOp("modify"), OldText: "a", NewText: "b",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			recorder := &diffUpdateRecorder{}
			observer := newDiffObserver(diffObserverOptions{sender: recorder})

			observer.FilesChanged(context.Background(), "call-1", []builtin.FileChange{tt.change})

			if len(recorder.updates) != 0 {
				t.Fatalf("updates = %#v, want none", recorder.updates)
			}
		})
	}
}

func TestDiffObserverSendsOneUpdatePerCall(t *testing.T) {
	recorder := &diffUpdateRecorder{}
	observer := newDiffObserver(diffObserverOptions{sender: recorder})
	changes := []builtin.FileChange{
		{Path: "/repo/a.bin", Op: builtin.FileChangeOp("create"), NewExists: true},
		{Path: "/repo/b.txt", Op: builtin.FileChangeOp("create"), NewText: "b\n", NewExists: true},
		{Path: "/repo/c.txt", Op: builtin.FileChangeOp("delete"), OldText: "c\n", OldExists: true},
		{
			Path: "/repo/e.txt", FromPath: "/repo/d.txt", Op: builtin.FileChangeOp("move"),
			OldText: "moved\n", NewText: "moved\n", OldExists: true, NewExists: true,
		},
	}

	observer.FilesChanged(context.Background(), "call-2", changes)

	if len(recorder.updates) != 1 {
		t.Fatalf("updates = %d, want 1", len(recorder.updates))
	}
	assertToolCallDiffUpdate(t, recorder.updates[0], "call-2", []wantDiff{
		{path: "/repo/b.txt", newText: "b\n"},
		{path: "/repo/c.txt", oldText: sdk.Ptr("c\n"), newText: ""},
		{path: "/repo/e.txt", oldText: sdk.Ptr("moved\n"), newText: "moved\n"},
	})
}

func TestDiffObserverEmptyChangesSendNoUpdate(t *testing.T) {
	for _, changes := range [][]builtin.FileChange{nil, {}} {
		recorder := &diffUpdateRecorder{}
		observer := newDiffObserver(diffObserverOptions{sender: recorder})

		observer.FilesChanged(context.Background(), "call-1", changes)

		if len(recorder.updates) != 0 {
			t.Fatalf("updates = %#v, want none", recorder.updates)
		}
	}
}

func TestUpdateSinkCompletionKeepsDiffContent(t *testing.T) {
	tests := []struct {
		name     string
		result   string
		wantText bool
	}{
		{name: "with result text", result: "applied 1 operation", wantText: true},
		{name: "without result text", result: "", wantText: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &fakeUpdateClient{}
			sink := newTestUpdateSink(t, updateSinkOptions{client: client})
			observer := newDiffObserver(diffObserverOptions{sender: sink})
			sink.Emit(output.NewToolCallStartedEvent(1, "mutate", "call-1", nil))
			observer.FilesChanged(context.Background(), "call-1", []builtin.FileChange{{
				Path: "/repo/edit.txt", Op: builtin.FileChangeOp("modify"),
				OldText: "before\n", NewText: "after\n", OldExists: true, NewExists: true,
			}})
			sink.Emit(output.NewToolCallFinishedEvent(1, "mutate", "call-1", tt.result, nil))
			flushUpdateSink(t, sink)

			notifications := client.recorded()
			if len(notifications) != 3 {
				t.Fatalf("updates = %d, want start, diff, completion", len(notifications))
			}
			if notifications[0].Update.ToolCall == nil || notifications[0].Update.ToolCall.ToolCallId != "call-1" {
				t.Fatalf("start update = %+v, want call-1 tool_call", notifications[0].Update)
			}
			assertToolCallDiffUpdate(t, notifications[1].Update, "call-1", []wantDiff{{
				path: "/repo/edit.txt", oldText: sdk.Ptr("before\n"), newText: "after\n",
			}})
			finish := notifications[2].Update.ToolCallUpdate
			if finish == nil || finish.Status == nil || *finish.Status != sdk.ToolCallStatusCompleted {
				t.Fatalf("completion update = %+v, want completed tool_call_update", notifications[2].Update)
			}
			if len(finish.Content) == 0 || finish.Content[0].Diff == nil {
				t.Fatalf("completion content = %+v, want the diff first", finish.Content)
			}
			diff := finish.Content[0].Diff
			if diff.Path != "/repo/edit.txt" || diff.NewText != "after\n" {
				t.Errorf("completion diff = %+v, want the mutate change", diff)
			}
			wantContent := 1
			if tt.wantText {
				wantContent = 2
			}
			if len(finish.Content) != wantContent {
				t.Fatalf("completion content entries = %d, want %d", len(finish.Content), wantContent)
			}
			if tt.wantText {
				block := finish.Content[1].Content
				if block == nil || block.Content.Text == nil || block.Content.Text.Text != tt.result {
					t.Errorf("completion text = %+v, want %q", finish.Content[1], tt.result)
				}
			}
			if active, diffs := updateSinkTrackingCounts(sink); active != 0 || diffs != 0 {
				t.Errorf("tracking after completion = active %d diffs %d, want none", active, diffs)
			}
			observer.FilesChanged(context.Background(), "call-1", []builtin.FileChange{{
				Path: "/repo/late.txt", Op: builtin.FileChangeOp("create"), NewText: "late\n", NewExists: true,
			}})
			flushUpdateSink(t, sink)
			if got := len(client.recorded()); got != 3 {
				t.Errorf("updates after late diff = %d, want 3", got)
			}
			if active, diffs := updateSinkTrackingCounts(sink); active != 0 || diffs != 0 {
				t.Errorf("late diff tracking = active %d diffs %d, want none", active, diffs)
			}
		})
	}
}

func TestUpdateSinkTracksDiffContentConcurrently(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})
	observer := newDiffObserver(diffObserverOptions{sender: sink})

	const calls = 16
	var wg sync.WaitGroup
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("call-%d", i)
			sink.Emit(output.NewToolCallStartedEvent(1, "mutate", id, nil))
			observer.FilesChanged(context.Background(), id, []builtin.FileChange{{
				Path: fmt.Sprintf("/repo/file-%d.txt", i), Op: builtin.FileChangeOp("create"),
				NewText: fmt.Sprintf("body %d\n", i), NewExists: true,
			}})
			sink.Emit(output.NewToolCallFinishedEvent(1, "mutate", id, "applied", nil))
		}(i)
	}
	wg.Wait()
	flushUpdateSink(t, sink)

	completed := make(map[sdk.ToolCallId]bool)
	for _, notification := range client.recorded() {
		update := notification.Update.ToolCallUpdate
		if update == nil || update.Status == nil || *update.Status != sdk.ToolCallStatusCompleted {
			continue
		}
		completed[update.ToolCallId] = true
		if len(update.Content) == 0 || update.Content[0].Diff == nil {
			t.Errorf("completion for %s content = %+v, want diff first", update.ToolCallId, update.Content)
		}
	}
	if len(completed) != calls {
		t.Fatalf("completed updates = %d, want %d", len(completed), calls)
	}
}

func TestUpdateSinkDropsScopedCallDiff(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})
	observer := newDiffObserver(diffObserverOptions{sender: sink})

	sink.Emit(output.WithAgentScope(output.NewToolCallStartedEvent(1, "mutate", "child-call", nil), "child-1"))
	observer.FilesChanged(context.Background(), "child-call", []builtin.FileChange{{
		Path: "/repo/child.txt", Op: builtin.FileChangeOp("create"), NewText: "child\n", NewExists: true,
	}})
	sink.Emit(output.WithAgentScope(output.NewToolCallFinishedEvent(1, "mutate", "child-call", "applied 1 operation(s)", nil), "child-1"))
	flushUpdateSink(t, sink)

	if got := client.recorded(); len(got) != 0 {
		t.Fatalf("scoped child diff emitted %d updates, want 0", len(got))
	}
	if active, diffs := updateSinkTrackingCounts(sink); active != 0 || diffs != 0 {
		t.Errorf("scoped child tracking = active %d diffs %d, want none", active, diffs)
	}
}

func TestUpdateSinkCloseClearsTracking(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})
	observer := newDiffObserver(diffObserverOptions{sender: sink})

	sink.Emit(output.NewToolCallStartedEvent(1, "mutate", "call-1", nil))
	observer.FilesChanged(context.Background(), "call-1", []builtin.FileChange{{
		Path: "/repo/edit.txt", Op: builtin.FileChangeOp("modify"),
		OldText: "before\n", NewText: "after\n", OldExists: true, NewExists: true,
	}})
	flushUpdateSink(t, sink)
	if active, diffs := updateSinkTrackingCounts(sink); active != 1 || diffs != 1 {
		t.Fatalf("tracking before close = active %d diffs %d, want 1 each", active, diffs)
	}

	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := sink.close(ctx); err != nil {
		t.Fatalf("sink.close() error = %v", err)
	}
	if active, diffs := updateSinkTrackingCounts(sink); active != 0 || diffs != 0 {
		t.Errorf("tracking after close = active %d diffs %d, want none", active, diffs)
	}
}

func TestUpdateSinkDoesNotTrackCallAfterCancel(t *testing.T) {
	client := &fakeUpdateClient{}
	sink := newTestUpdateSink(t, updateSinkOptions{client: client})
	observer := newDiffObserver(diffObserverOptions{sender: sink})

	sink.cancel()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if err := sink.join(ctx); err != nil {
		t.Fatalf("sink.join() error = %v", err)
	}

	sink.Emit(output.NewToolCallStartedEvent(1, "mutate", "late-call", nil))
	observer.FilesChanged(context.Background(), "late-call", []builtin.FileChange{{
		Path: "/repo/late.txt", Op: builtin.FileChangeOp("create"), NewText: "late\n", NewExists: true,
	}})

	if got := client.recorded(); len(got) != 0 {
		t.Fatalf("canceled sink emitted %d updates, want 0", len(got))
	}
	if active, diffs := updateSinkTrackingCounts(sink); active != 0 || diffs != 0 {
		t.Errorf("canceled tracking = active %d diffs %d, want none", active, diffs)
	}
}

func updateSinkTrackingCounts(sink *updateSink) (activeCalls, diffContent int) {
	sink.diffMu.Lock()
	defer sink.diffMu.Unlock()
	return len(sink.activeCalls), len(sink.diffContent)
}

func TestDiffObserverNilSafe(t *testing.T) {
	change := []builtin.FileChange{{
		Path: "/repo/a.txt", Op: builtin.FileChangeOp("create"), NewText: "a\n", NewExists: true,
	}}

	var nilObserver *diffObserver
	nilObserver.FilesChanged(context.Background(), "call-1", change)

	nilSender := newDiffObserver(diffObserverOptions{})
	nilSender.FilesChanged(context.Background(), "call-1", change)

	recorder := &diffUpdateRecorder{}
	observer := newDiffObserver(diffObserverOptions{sender: recorder})
	observer.FilesChanged(context.Background(), "", change)
	observer.FilesChanged(context.Background(), strings.Repeat(" ", 3), change)

	if len(recorder.updates) != 0 {
		t.Fatalf("updates = %#v, want none", recorder.updates)
	}
}
