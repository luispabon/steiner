package builtin

import (
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/luispabon/steiner/internal/tool"
)

const (
	fileChangeCreate FileChangeOp = "create"
	fileChangeModify FileChangeOp = "modify"
	fileChangeDelete FileChangeOp = "delete"
	fileChangeMove   FileChangeOp = "move"
)

// mutateMoveEdge is one planned move between absolute paths.
type mutateMoveEdge struct {
	from string
	to   string
}

// recordOperation captures the planning facts post-commit FileChange
// correlation needs, only when an observer is installed.
func (p *mutatePlanner) recordOperation(op MutateOperation, movesBefore int) {
	if p.env.ChangeObserver == nil {
		return
	}
	if len(p.result.Moved) > movesBefore {
		p.recordMoveEdge(op)
		return
	}
	p.recordExistenceOps(op)
}

// recordMoveEdge remembers a move operation's resolved endpoints so the
// post-commit notification can correlate move chains.
func (p *mutatePlanner) recordMoveEdge(op MutateOperation) {
	from, fromErr := p.resolvePath(op.From)
	to, toErr := p.resolvePath(op.To)
	if fromErr != nil || toErr != nil {
		return
	}
	p.moves = append(p.moves, mutateMoveEdge{from: from, to: to})
}

// recordExistenceOps marks paths whose creation or removal overlaps later
// move chains, which then cannot collapse to a unique source/destination pair.
func (p *mutatePlanner) recordExistenceOps(op MutateOperation) {
	opType := strings.TrimSpace(op.Type)
	if opType != "create" && opType != "delete_file" {
		return
	}
	absPath, err := p.resolvePath(op.Path)
	if err != nil {
		return
	}
	if p.existenceOps == nil {
		p.existenceOps = make(map[string]struct{})
	}
	p.existenceOps[absPath] = struct{}{}
}

// notifyFileChanges sends committed per-file changes to Env.ChangeObserver.
// It is called once after a successful commit and does nothing when no
// observer is installed.
func (p *mutatePlanner) notifyFileChanges() {
	if p.env.ChangeObserver == nil {
		return
	}
	ctx := p.context()
	callID, _ := ctx.Value(tool.ExecutionCallIDKey{}).(string)
	p.env.ChangeObserver.FilesChanged(ctx, callID, p.fileChanges())
}

// fileChanges derives the net per-file changes for the committed states.
// Moves are collapsed when a unique source/destination pair exists; otherwise
// per-path create, modify, and delete entries preserve every changed path.
func (p *mutatePlanner) fileChanges() []FileChange {
	moveChanges, consumed := p.moveChanges()
	changes := moveChanges
	for path, state := range p.states {
		if !state.touched {
			continue
		}
		if _, ok := consumed[path]; ok {
			continue
		}
		if change, ok := stateFileChange(state); ok {
			changes = append(changes, change)
		}
	}
	sort.SliceStable(changes, func(i, j int) bool {
		if changes[i].Path != changes[j].Path {
			return changes[i].Path < changes[j].Path
		}
		if changes[i].FromPath != changes[j].FromPath {
			return changes[i].FromPath < changes[j].FromPath
		}
		return changes[i].Op < changes[j].Op
	})
	return changes
}

func stateFileChange(state *mutateFileState) (FileChange, bool) {
	if !state.originalExists && !state.exists {
		return FileChange{}, false
	}
	op := fileChangeModify
	switch {
	case !state.originalExists:
		op = fileChangeCreate
	case !state.exists:
		op = fileChangeDelete
	}
	return FileChange{
		Path:      state.path,
		Op:        op,
		OldText:   fileChangeText(state.original, state.originalExists),
		NewText:   fileChangeText(state.content, state.exists),
		OldBinary: fileChangeBinary(state.original, state.originalExists),
		NewBinary: fileChangeBinary(state.content, state.exists),
		OldExists: state.originalExists,
		NewExists: state.exists,
	}, true
}

func fileChangeText(content []byte, exists bool) string {
	if !exists || !utf8.Valid(content) {
		return ""
	}
	return string(content)
}

func fileChangeBinary(content []byte, exists bool) bool {
	return exists && !utf8.Valid(content)
}

// moveGraph indexes valid move edges by source and counts incoming and
// outgoing edges for chain collapse safety checks.
type moveGraph struct {
	out       map[string][]mutateMoveEdge
	inDegree  map[string]int
	outDegree map[string]int
}

func (p *mutatePlanner) buildMoveGraph() moveGraph {
	graph := moveGraph{
		out:       make(map[string][]mutateMoveEdge, len(p.moves)),
		inDegree:  make(map[string]int, len(p.moves)),
		outDegree: make(map[string]int, len(p.moves)),
	}
	for _, edge := range p.moves {
		if edge.from == edge.to {
			continue
		}
		if _, ok := p.states[edge.from]; !ok {
			continue
		}
		if _, ok := p.states[edge.to]; !ok {
			continue
		}
		graph.out[edge.from] = append(graph.out[edge.from], edge)
		graph.outDegree[edge.from]++
		graph.inDegree[edge.to]++
	}
	return graph
}

func (g moveGraph) chainTerminator(path string, state *mutateFileState) bool {
	return !state.originalExists && state.exists && g.inDegree[path] == 1 && g.outDegree[path] == 0
}

func (g moveGraph) chainIntermediate(path string, state *mutateFileState) bool {
	return !state.originalExists && !state.exists && g.inDegree[path] == 1 && g.outDegree[path] == 1
}

func (p *mutatePlanner) moveChanges() ([]FileChange, map[string]struct{}) {
	graph := p.buildMoveGraph()
	consumed := make(map[string]struct{})
	var changes []FileChange
	for _, edge := range p.moves {
		change, paths, ok := p.collapseMoveChain(edge, graph, consumed)
		if !ok {
			continue
		}
		for _, path := range paths {
			consumed[path] = struct{}{}
		}
		changes = append(changes, change)
	}
	return changes, consumed
}

// canStartMoveChain reports whether start begins an uncollapsed linear chain.
func (p *mutatePlanner) canStartMoveChain(start mutateMoveEdge, graph moveGraph) bool {
	state, ok := p.states[start.from]
	if !ok || !state.originalExists || state.exists {
		return false
	}
	if p.pathHasExistenceOp(start.from) {
		return false
	}
	if graph.inDegree[start.from] != 0 || graph.outDegree[start.from] != 1 {
		return false
	}
	outs := graph.out[start.from]
	return len(outs) == 1 && outs[0] == start
}

func (p *mutatePlanner) pathHasExistenceOp(path string) bool {
	_, ok := p.existenceOps[path]
	return ok
}

func (p *mutatePlanner) chainNextState(cur mutateMoveEdge, consumed map[string]struct{}, visited map[string]struct{}) (*mutateFileState, bool) {
	if _, ok := consumed[cur.to]; ok {
		return nil, false
	}
	state, ok := p.states[cur.to]
	if !ok {
		return nil, false
	}
	if p.pathHasExistenceOp(cur.to) {
		return nil, false
	}
	if _, seen := visited[cur.to]; seen {
		return nil, false
	}
	return state, true
}

func committedMoveChange(from, to *mutateFileState) FileChange {
	return FileChange{
		Path:      to.path,
		FromPath:  from.path,
		Op:        fileChangeMove,
		OldText:   fileChangeText(from.original, from.originalExists),
		NewText:   fileChangeText(to.content, to.exists),
		OldBinary: fileChangeBinary(from.original, from.originalExists),
		NewBinary: fileChangeBinary(to.content, to.exists),
		OldExists: from.originalExists,
		NewExists: to.exists,
	}
}

// collapseMoveChain walks one linear move chain from a disappearing original
// source to an appearing destination through absent-everywhere intermediates.
// Any overlap with creates, deletes, or other moves leaves the chain uncollapsed
// so the caller emits per-path net changes instead.
func (p *mutatePlanner) collapseMoveChain(start mutateMoveEdge, graph moveGraph, consumed map[string]struct{}) (FileChange, []string, bool) {
	if !p.canStartMoveChain(start, graph) {
		return FileChange{}, nil, false
	}
	startState := p.states[start.from]
	visited := map[string]struct{}{start.from: {}}
	paths := []string{start.from}
	cur := start
	for {
		nextState, ok := p.chainNextState(cur, consumed, visited)
		if !ok {
			return FileChange{}, nil, false
		}
		visited[cur.to] = struct{}{}
		paths = append(paths, cur.to)
		if graph.chainTerminator(cur.to, nextState) {
			return committedMoveChange(startState, nextState), paths, true
		}
		if !graph.chainIntermediate(cur.to, nextState) {
			return FileChange{}, nil, false
		}
		nextOut := graph.out[cur.to]
		if len(nextOut) != 1 {
			return FileChange{}, nil, false
		}
		cur = nextOut[0]
	}
}
