package acp

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/luispabon/steiner/internal/tool/builtin"
)

func TestEnsureHostInstallsToolEnvHooks(t *testing.T) {
	tests := []struct {
		name       string
		caps       clientCapabilities
		wantEditor bool
	}{
		{name: "no fs capabilities", caps: clientCapabilities{}},
		{name: "read capability only", caps: clientCapabilities{readTextFile: true}},
		{name: "write capability only", caps: clientCapabilities{writeTextFile: true}},
		{name: "both fs capabilities", caps: clientCapabilities{readTextFile: true, writeTextFile: true}, wantEditor: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sess, root := newBootstrapSession(t, "bootstrap-hooks")
			extra := mustEvalSymlinks(t, mustMkdir(t, filepath.Join(t.TempDir(), "extra")))
			sess.extraRoots = []string{extra}
			host := &testSessionHost{session: newBootstrapInteractiveSession(t)}
			factory := &bootstrapScriptedFactory{build: func(context.Context, int, SessionSpec) (SessionHost, error) {
				return host, nil
			}}
			sink := newTestUpdateSink(t, updateSinkOptions{client: &fakeUpdateClient{}, caps: tt.caps})
			opts := ServerOptions{Factory: factory, TrustProcessWide: true}
			ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
			defer cancel()

			if _, err := sess.ensureHost(ctx, liveBootstrapContext(t), opts, &bootstrapPermissionClient{}, sink); err != nil {
				t.Fatalf("ensureHost() error = %v", err)
			}
			spec := factory.specAt(0)
			if len(spec.ToolEnvOptions) == 0 {
				t.Fatal("ToolEnvOptions empty, want the session hooks")
			}
			env := builtin.Env{}
			for _, opt := range spec.ToolEnvOptions {
				opt(&env)
			}
			if env.ChangeObserver == nil {
				t.Error("ChangeObserver = nil, want the diff observer")
			}
			if env.FileReader == nil && env.FileCommitter == nil && !tt.wantEditor {
				return
			}
			if !tt.wantEditor {
				t.Fatalf("editor hooks installed = reader %v committer %v, want none", env.FileReader, env.FileCommitter)
			}
			if _, ok := env.FileReader.(*editorFileIO); !ok {
				t.Errorf("FileReader = %T, want *editorFileIO", env.FileReader)
			}
			if _, ok := env.FileCommitter.(*editorFileIO); !ok {
				t.Fatalf("FileCommitter = %T, want *editorFileIO", env.FileCommitter)
			}
			for _, path := range []string{
				filepath.Join(root, "note.txt"),
				filepath.Join(extra, "extra.txt"),
			} {
				if !env.FileCommitter.Handles(path) {
					t.Errorf("FileCommitter.Handles(%q) = false, want the session root or extra root served", path)
				}
			}
			for _, path := range []string{
				filepath.Join(root, ".steiner", "plans", "plan.md"),
				filepath.Join(filepath.Dir(root), "outside.txt"),
			} {
				if env.FileCommitter.Handles(path) {
					t.Errorf("FileCommitter.Handles(%q) = true, want local disk", path)
				}
			}
		})
	}
}
