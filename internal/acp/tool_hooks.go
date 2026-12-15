package acp

import (
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// toolEnvOptions returns the builtin.Env hooks an ACP session installs through
// SessionSpec.ToolEnvOptions. The diff observer is installed whenever the
// session events are its updateSink; the editor file I/O adapter is added only
// when the client advertised both fs/read_text_file and fs/write_text_file.
// Sub-agent tools reuse the parent tool handlers, so these hooks also apply to
// their read and mutate calls; the sink drops scoped child-agent events and
// emits diffs only for in-flight unscoped calls, so sub-agent mutate diffs are
// dropped until child sessions route them.
func (s *acpSession) toolEnvOptions(events output.EventSink, client clientConn) ([]func(*builtin.Env), error) {
	sink, ok := events.(*updateSink)
	if !ok {
		return nil, nil
	}
	observer := newDiffObserver(diffObserverOptions{sender: sink})
	options := []func(*builtin.Env){
		func(env *builtin.Env) { env.ChangeObserver = observer },
	}
	if !editorFileIOEnabled(sink.caps) {
		return options, nil
	}
	roots := make([]string, 0, 1+len(s.extraRoots))
	roots = append(roots, s.cwd)
	roots = append(roots, s.extraRoots...)
	fio, err := newEditorFileIO(editorFileIOOptions{conn: client, sessionID: s.id, roots: roots})
	if err != nil {
		return nil, err
	}
	options = append(options, func(env *builtin.Env) {
		env.FileReader = fio
		env.FileCommitter = fio
	})
	return options, nil
}
