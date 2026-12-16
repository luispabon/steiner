package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

const fileHookTestCallID = "call-mutate-1"

// fileHookClient is a thread-safe in-memory ACP client for protocol tests that
// exercise the editor file hooks over the real SDK pipe.
type fileHookClient struct {
	mu      sync.Mutex
	buffers map[string]string
	reads   []sdk.ReadTextFileRequest
	writes  []sdk.WriteTextFileRequest
	updates []sdk.SessionNotification
	changed chan struct{}
}

func newFileHookClient(buffers map[string]string) *fileHookClient {
	if buffers == nil {
		buffers = map[string]string{}
	}
	return &fileHookClient{buffers: buffers, changed: make(chan struct{})}
}

func (c *fileHookClient) broadcastLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *fileHookClient) RequestPermission(context.Context, sdk.RequestPermissionRequest) (sdk.RequestPermissionResponse, error) {
	return sdk.RequestPermissionResponse{}, errors.New("unexpected permission request")
}

func (c *fileHookClient) SessionUpdate(_ context.Context, params sdk.SessionNotification) error {
	c.mu.Lock()
	c.updates = append(c.updates, params)
	c.broadcastLocked()
	c.mu.Unlock()
	return nil
}

func (c *fileHookClient) ReadTextFile(_ context.Context, req sdk.ReadTextFileRequest) (sdk.ReadTextFileResponse, error) {
	c.mu.Lock()
	c.reads = append(c.reads, req)
	content, ok := c.buffers[req.Path]
	c.mu.Unlock()
	if !ok {
		return sdk.ReadTextFileResponse{}, &sdk.RequestError{Code: editorResourceNotFoundCode, Message: "file not found"}
	}
	return sdk.ReadTextFileResponse{Content: content}, nil
}

func (c *fileHookClient) WriteTextFile(_ context.Context, req sdk.WriteTextFileRequest) (sdk.WriteTextFileResponse, error) {
	c.mu.Lock()
	c.writes = append(c.writes, req)
	c.buffers[req.Path] = req.Content
	c.broadcastLocked()
	c.mu.Unlock()
	return sdk.WriteTextFileResponse{}, nil
}

func (c *fileHookClient) snapshot() (reads []sdk.ReadTextFileRequest, writes []sdk.WriteTextFileRequest) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]sdk.ReadTextFileRequest(nil), c.reads...), append([]sdk.WriteTextFileRequest(nil), c.writes...)
}

func (c *fileHookClient) buffer(path string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buffers[path]
}

func (c *fileHookClient) waitCompletedToolCall(t *testing.T, sessionID sdk.SessionId, callID string) sdk.SessionToolCallUpdate {
	t.Helper()
	deadline := time.After(testTimeout)
	for {
		c.mu.Lock()
		for _, notification := range c.updates {
			update := notification.Update.ToolCallUpdate
			if notification.SessionId != sessionID || update == nil || update.ToolCallId != sdk.ToolCallId(callID) {
				continue
			}
			if update.Status != nil && *update.Status == sdk.ToolCallStatusCompleted {
				c.mu.Unlock()
				return *update
			}
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-deadline:
			t.Fatalf("timed out waiting for completed tool_call_update %q", callID)
			return sdk.SessionToolCallUpdate{}
		}
	}
}

func initializeFileHookClient(t *testing.T, client *sdk.ClientSideConnection, fsCaps bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	req := sdk.InitializeRequest{ProtocolVersion: sdk.ProtocolVersion(sdk.WireProtocolVersion)}
	if fsCaps {
		req.ClientCapabilities = sdk.ClientCapabilities{
			Fs: sdk.FileSystemCapabilities{ReadTextFile: true, WriteTextFile: true},
		}
	}
	if _, err := client.Initialize(ctx, req); err != nil {
		t.Fatalf("Initialize() error = %v", err)
	}
}

func fileHookMutateRunnerWithOps(spec SessionSpec, operations []any) func(*interactive.Session, context.Context, interactive.RunInput) (interactive.RunResult, error) {
	return func(live *interactive.Session, ctx context.Context, in interactive.RunInput) (interactive.RunResult, error) {
		policy := tool.NewPathPolicy(spec.ProjectRoot, config.PathsConfig{ProjectRootOnly: true})
		env := builtin.Env{
			WorkDir:      spec.ProjectRoot,
			PathPolicy:   &policy,
			FileObserved: func(string) bool { return true },
		}
		for _, opt := range spec.ToolEnvOptions {
			opt(&env)
		}
		toolDef := builtin.NewMutateTool(env)
		input := map[string]any{"operations": operations}
		live.EventSink().Emit(output.NewToolCallStartedEvent(1, "mutate", fileHookTestCallID, input))
		toolCtx := context.WithValue(ctx, tool.ExecutionCallIDKey{}, fileHookTestCallID)
		result, err := toolDef.Handler(toolCtx, input)
		text := ""
		if err != nil {
			text = err.Error()
		} else if got, ok := result.(*builtin.MutateResult); ok {
			text = fmt.Sprintf("applied %d operation(s)", got.OperationsApplied)
		}
		live.EventSink().Emit(output.NewToolCallFinishedEvent(1, "mutate", fileHookTestCallID, text, err))
		return promptTestCompleted(in, "done"), nil
	}
}

func runFileHookMutatePromptWithOps(t *testing.T, root string, fsCaps bool, buffers map[string]string, operations []any) (*fileHookClient, sdk.SessionToolCallUpdate) {
	t.Helper()
	client := newFileHookClient(buffers)
	lives := make(chan *wiringLive, 1)
	factory := wiringFactory(lives, func(spec SessionSpec) wiringLiveOptions {
		return wiringLiveOptions{runner: fileHookMutateRunnerWithOps(spec, operations)}
	})
	opts := ServerOptions{Factory: factory, LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil)}
	sdkClient, _, _, _ := startLifecyclePipe(t, opts, client)
	initializeFileHookClient(t, sdkClient, fsCaps)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()

	resp, err := sdkClient.NewSession(ctx, sdk.NewSessionRequest{Cwd: root, McpServers: []sdk.McpServer{}})
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if _, err := sdkClient.Prompt(ctx, sdk.PromptRequest{
		SessionId: resp.SessionId,
		Prompt:    []sdk.ContentBlock{sdk.TextBlock("edit the file")},
	}); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	return client, client.waitCompletedToolCall(t, resp.SessionId, fileHookTestCallID)
}

func runFileHookMutatePrompt(t *testing.T, root string, fsCaps bool, buffers map[string]string, target, oldString, newString string) (*fileHookClient, sdk.SessionToolCallUpdate) {
	t.Helper()
	return runFileHookMutatePromptWithOps(t, root, fsCaps, buffers, []any{replaceOperation(target, oldString, newString)})
}

func assertCompletionKeepsDiff(t *testing.T, update sdk.SessionToolCallUpdate, path, oldText, newText string) {
	t.Helper()
	if len(update.Content) == 0 || update.Content[0].Diff == nil {
		t.Fatalf("completion content = %+v, want the diff first", update.Content)
	}
	diff := update.Content[0].Diff
	if diff.Path != path || diff.NewText != newText {
		t.Errorf("completion diff = %+v, want path %q newText %q", diff, path, newText)
	}
	if diff.OldText == nil || *diff.OldText != oldText {
		t.Errorf("completion diff oldText = %v, want %q", diff.OldText, oldText)
	}
	var text strings.Builder
	for _, entry := range update.Content[1:] {
		if entry.Content != nil && entry.Content.Content.Text != nil {
			text.WriteString(entry.Content.Content.Text.Text)
		}
	}
	if !strings.Contains(text.String(), "applied 1") {
		t.Errorf("completion text = %q, want the mutate result text", text.String())
	}
}

func TestProtocolMutateRoutesThroughEditorAndKeepsDiff(t *testing.T) {
	isolateHome(t)
	root := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(t.TempDir(), "project")))
	notePath := mustWriteFile(t, filepath.Join(root, "note.txt"), "disk one\n")

	client, completion := runFileHookMutatePrompt(t, root, true,
		map[string]string{notePath: "dirty one\n"}, "note.txt", "dirty one", "DIRTY ONE")

	reads, writes := client.snapshot()
	if len(reads) == 0 {
		t.Error("client reads = 0, want the editor buffer consulted")
	}
	if len(writes) != 1 || writes[0].Path != notePath || writes[0].Content != "DIRTY ONE\n" {
		t.Fatalf("client writes = %+v, want one write of %q", writes, notePath)
	}
	if buf := client.buffer(notePath); buf != "DIRTY ONE\n" {
		t.Errorf("editor buffer = %q, want the edited content", buf)
	}
	if disk := readEditorDiskFile(t, notePath); disk != "disk one\n" {
		t.Errorf("disk content = %q, want it untouched", disk)
	}
	assertCompletionKeepsDiff(t, completion, notePath, "dirty one\n", "DIRTY ONE\n")
}

func TestProtocolMutateWithoutFSCapsWritesDiskAndKeepsDiff(t *testing.T) {
	isolateHome(t)
	root := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(t.TempDir(), "project")))
	notePath := mustWriteFile(t, filepath.Join(root, "note.txt"), "disk one\n")

	client, completion := runFileHookMutatePrompt(t, root, false, nil,
		"note.txt", "disk one", "LOCAL ONE")

	reads, writes := client.snapshot()
	if len(reads) != 0 || len(writes) != 0 {
		t.Errorf("client file calls = reads %d writes %d, want none", len(reads), len(writes))
	}
	if disk := readEditorDiskFile(t, notePath); disk != "LOCAL ONE\n" {
		t.Errorf("disk content = %q, want the local edit", disk)
	}
	assertCompletionKeepsDiff(t, completion, notePath, "disk one\n", "LOCAL ONE\n")
}

func TestProtocolMutateDeleteKeepsDiff(t *testing.T) {
	isolateHome(t)
	root := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(t.TempDir(), "project")))
	oldPath := mustWriteFile(t, filepath.Join(root, "old.txt"), "bye\n")

	client, completion := runFileHookMutatePromptWithOps(t, root, false, nil, []any{
		map[string]any{"type": "delete_file", "path": "old.txt"},
	})

	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stat %s = %v, want the file deleted", oldPath, err)
	}
	reads, writes := client.snapshot()
	if len(reads) != 0 || len(writes) != 0 {
		t.Errorf("client file calls = reads %d writes %d, want none", len(reads), len(writes))
	}
	assertCompletionKeepsDiff(t, completion, oldPath, "bye\n", "")
}

func TestProtocolMutateSteinerPathStaysLocal(t *testing.T) {
	isolateHome(t)
	root := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(t.TempDir(), "project")))
	planPath := mustWriteFile(t, filepath.Join(root, ".steiner", "plans", "plan.md"), "plan\n")

	client, completion := runFileHookMutatePrompt(t, root, true,
		map[string]string{planPath: "dirty plan\n"}, ".steiner/plans/plan.md", "plan", "PLAN")

	reads, writes := client.snapshot()
	if len(reads) != 0 || len(writes) != 0 {
		t.Errorf("client file calls = reads %d writes %d, want none for .steiner", len(reads), len(writes))
	}
	if disk := readEditorDiskFile(t, planPath); disk != "PLAN\n" {
		t.Errorf("disk content = %q, want the local edit", disk)
	}
	assertCompletionKeepsDiff(t, completion, planPath, "plan\n", "PLAN\n")
}
