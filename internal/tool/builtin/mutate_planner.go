package builtin

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

type mutatePlanner struct {
	env Env
	// ctx is the request context; nil only in direct test planners.
	ctx     context.Context
	states  map[string]*mutateFileState
	result  MutateResult
	applied int
	// totalOps is len(input operations), the full length StartLines is
	// allocated to so non-replace slots hold 0 placeholders.
	totalOps int
	// samplesUsed counts raw match samples recorded this call, so the
	// capture_bodies sample cap applies across the whole batch.
	samplesUsed int
	// moves records resolved move endpoints in operation order for
	// post-commit FileChange correlation.
	moves []mutateMoveEdge
	// existenceOps marks paths recreated or removed by create/delete_file
	// operations, so move chains that overlap them fall back to net changes.
	existenceOps map[string]struct{}
}

// errMutateFatal marks a stateFor I/O failure (stat or read) that must abort
// the whole call immediately rather than accumulate alongside per-operation
// mistakes — continuing to plan against an unknown filesystem state is not
// meaningful, unlike a bad anchor or a stale hash on one operation.
var errMutateFatal = errors.New("mutate: fatal I/O error")

func (p *mutatePlanner) run(in MutateInput) *MutateResult {
	p.totalOps = len(in.Operations)
	if len(in.Operations) == 0 {
		p.recordFailureDetail("", "", ReasonInvalidField)
		return p.fail("mutate: operations is required", 0)
	}

	var failures []mutateFailure
	firstFailureIndex := make(map[string]int)

	for i, op := range in.Operations {
		snapshot := snapshotMutateStates(p.states)
		movesBefore := len(p.result.Moved)
		err := p.planOperation(i+1, op)
		if err == nil {
			p.recordOperation(op, movesBefore)
			p.applied++
			continue
		}
		if errors.Is(err, errMutateFatal) {
			p.recordFailure(op, err)
			result := p.fail(err.Error(), len(in.Operations))
			if len(failures) > 0 {
				result.OperationsFailed = len(failures) + 1
				result.OperationsSkipped = 0
			}
			return result
		}

		// Discard any state mutated by the failed operation before it hit
		// its failing check (planCreate/planWrite/planReplace mutate
		// state.content ahead of the assertion check in
		// recordTextOperation) — otherwise a later operation could plan
		// against a phantom edit that was never committed.
		p.states = snapshot
		failures = append(failures, p.recordPlanFailure(i+1, op, err, firstFailureIndex))
	}

	if len(failures) > 0 {
		p.result.clearCommittedMetadata()
		p.result.OperationsFailed = len(failures)
		p.result.OperationsRolledBack = p.applied
		p.result.OperationsSkipped = 0
		p.result.Output = buildMultiFailureOutput(failures, len(in.Operations))
		return &p.result
	}

	p.finalizeResult()
	dirtyPaths, commitFailure, err := p.commit()
	if err != nil {
		return p.handleCommitFailure(len(in.Operations), dirtyPaths, commitFailure, err)
	}
	p.result.OperationsApplied = p.applied
	p.notifyFileChanges()
	p.trimSuccessResult()
	return &p.result
}

// handleCommitFailure records a commit-phase failure and returns the result.
// A rollback that left files inconsistent reports the dirty paths instead of
// clearing committed metadata.
func (p *mutatePlanner) handleCommitFailure(totalOps int, dirtyPaths []string, commitFailure mutateCommitFailure, err error) *MutateResult {
	p.result.OperationsFailed = 1
	p.result.OperationsRolledBack = totalOps
	// The dirty-rollback branch below does not call clearCommittedMetadata.
	p.result.StartLines = nil
	for i := range p.result.OperationResults {
		p.result.OperationResults[i].Applied = false
		p.result.OperationResults[i].FileHash = ""
	}
	reason := classifyMutateError(err)
	if len(dirtyPaths) > 0 {
		slashDirty := make([]string, len(dirtyPaths))
		for i, dp := range dirtyPaths {
			slashDirty[i] = filepath.ToSlash(dp)
		}
		p.result.Paths = slashDirty
		p.result.Modified = slashDirty
		p.result.Output = fmt.Sprintf("mutate: commit failed with rollback failure: %v — the following files are in an inconsistent state: %s", err, strings.Join(dirtyPaths, ", "))
		for _, dp := range dirtyPaths {
			p.recordFailureDetail(commitFailure.op, dp, reason)
		}
	} else {
		p.result.clearCommittedMetadata()
		p.result.Output = fmt.Sprintf("mutate: commit failed: %v", err)
		p.recordFailureDetail(commitFailure.op, commitFailure.path, reason)
	}
	return &p.result
}

// trimSuccessResult trims the success envelope to only what the model does not
// already have.
func (p *mutatePlanner) trimSuccessResult() {
	p.result.Paths = nil
	kept := p.result.OperationResults[:0]
	for _, op := range p.result.OperationResults {
		if op.MatchCount > 1 {
			kept = append(kept, MutateOperationResult{
				Index:      op.Index,
				Type:       op.Type,
				Path:       op.Path,
				MatchCount: op.MatchCount,
			})
		}
	}
	if len(kept) == 0 {
		p.result.OperationResults = nil
	} else {
		p.result.OperationResults = kept
	}
	p.result.Output = ""
}

// recordPlanFailure builds the mutateFailure record for one non-fatal
// plan-phase error: it resolves a display path and marks the failure as
// cascading if firstFailureIndex already saw a failure on the same absolute
// path, then also feeds the tool diagnostics failures slice via
// recordFailure.
func (p *mutatePlanner) recordPlanFailure(index int, op MutateOperation, err error, firstFailureIndex map[string]int) mutateFailure {
	rawPath := op.Path
	if rawPath == "" {
		rawPath = op.From
	}
	displayPath := rawPath
	var cascadeOp int
	if absPath, resolveErr := p.resolvePath(rawPath); resolveErr == nil {
		displayPath = p.displayPathFor(absPath)
		if idx, ok := firstFailureIndex[absPath]; ok {
			cascadeOp = idx
		} else {
			firstFailureIndex[absPath] = index
		}
	}
	p.recordFailure(op, err)
	return mutateFailure{
		index:     index,
		opType:    strings.TrimSpace(op.Type),
		path:      displayPath,
		err:       err,
		cascadeOp: cascadeOp,
	}
}

// recordFailure classifies a plan-phase error against the operation that
// produced it and records it for the tool diagnostics stream.
func (p *mutatePlanner) recordFailure(op MutateOperation, err error) {
	path := op.Path
	if path == "" {
		path = op.From
	}
	// The label is fixed so an unrecognised type never reaches the diagnostics stream.
	label, _ := classifyOpType(op.Type)
	failure := mutateOpFailure{
		op:     label,
		reason: classifyMutateError(err),
		path:   path,
	}
	var matchErr *matchFailureError
	if errors.As(err, &matchErr) {
		failure.match = matchErr.match
		failure.sample = matchErr.sample
	}
	p.result.failures = append(p.result.failures, failure)
}

func (p *mutatePlanner) recordFailureDetail(op, path, reason string) {
	p.result.failures = append(p.result.failures, mutateOpFailure{op: op, reason: reason, path: path})
}

func (p *mutatePlanner) fail(message string, total int) *MutateResult {
	p.result.clearCommittedMetadata()
	p.result.OperationsFailed = 1
	p.result.OperationsRolledBack = p.applied
	skipped := total - p.applied - 1
	if skipped > 0 {
		p.result.OperationsSkipped = skipped
	}
	p.result.Output = message
	return &p.result
}

func (p *mutatePlanner) planOperation(index int, op MutateOperation) error {
	if err := validateFields(index, op); err != nil {
		return err
	}
	if err := validateRequired(index, op); err != nil {
		return err
	}
	opType := strings.TrimSpace(op.Type)
	if err := p.checkOperationConflict(index, op, opType); err != nil {
		return err
	}
	var err error
	switch opType {
	case "create":
		err = p.planCreate(index, op)
	case "write":
		err = p.planWrite(index, op)
	case "replace":
		err = p.planReplace(index, op)
	case "delete_file":
		err = p.planDelete(index, op)
	case "move":
		err = p.planMove(index, op)
	case "":
		return fmt.Errorf("mutate: operation %d: type is required; valid types: %s", index, strings.Join(validOpTypes, ", "))
	default:
		return fmt.Errorf("mutate: operation %d: unsupported type %q; valid types: %s", index, op.Type, strings.Join(validOpTypes, ", "))
	}
	if err != nil {
		return err
	}
	p.markOperationIntent(op, opType)
	return nil
}

func (p *mutatePlanner) verifyFileHash(index int, opType string, state *mutateFileState, fileHash string) error {
	if fileHash == "" {
		return nil // optional — backward compat
	}
	if !state.exists {
		return fmt.Errorf("mutate: operation %d %s: file_hash requires an existing file, but %s does not exist", index, opType, state.displayPath)
	}
	if state.isDir {
		return fmt.Errorf("mutate: operation %d %s: file_hash requires a file, but %s is a directory", index, opType, state.displayPath)
	}
	actual := FileContentHash(state.original)
	if actual != fileHash {
		return fmt.Errorf("mutate: operation %d %s: file_hash mismatch on %s — expected %s, got %s (file changed since last read; re-read to get fresh hash)", index, opType, state.displayPath, fileHash, actual)
	}
	return nil
}

// verifyObserved enforces the replace-operation observation guard: an
// existing-file replace must be backed by either an observed read this
// session or an explicit file_hash. fileHash is passed separately (rather
// than read off op) since verifyFileHash above already validated it when
// non-empty — a mismatch there returns before this runs.
func (p *mutatePlanner) verifyObserved(index int, state *mutateFileState, fileHash string) error {
	if fileHash != "" {
		return nil
	}
	if p.env.FileObserved != nil && p.env.FileObserved(state.path) {
		return nil
	}
	return fmt.Errorf("mutate: operation %d replace: %s not read this session and no file_hash supplied — bash output (cat, sed, head, tail) does not count as a read; use read (a small offset/limit around the edit is enough for files under 1MB), or pass the file_hash from a read result; for files over 1MB, compute the file_hash yourself (CRC32-IEEE over lines with trailing tabs, spaces and CR trimmed, 8 uppercase hex digits)", index, state.displayPath)
}

func (p *mutatePlanner) textState(index int, opType, path string) (*mutateFileState, error) {
	state, err := p.stateFor(path, stateIntentContent)
	if err != nil {
		return nil, fmt.Errorf("mutate: operation %d %s: %w", index, opType, err)
	}
	if !state.exists {
		return nil, fmt.Errorf("mutate: operation %d %s: %s does not exist", index, opType, state.displayPath)
	}
	if state.isDir {
		return nil, fmt.Errorf("mutate: operation %d %s: %s is a directory", index, opType, state.displayPath)
	}
	if isBinary(state.content) {
		return nil, fmt.Errorf("mutate: operation %d %s: %s appears to be binary", index, opType, state.displayPath)
	}
	return state, nil
}

func (p *mutatePlanner) finalizeResult() {
	for _, state := range p.states {
		if state.touched {
			displayPath := filepath.ToSlash(state.displayPath)
			p.result.Paths = appendUnique(p.result.Paths, displayPath)
			if state.exists && !state.isDir {
				if p.result.FileHashes == nil {
					p.result.FileHashes = make(map[string]string)
				}
				p.result.FileHashes[displayPath] = FileContentHash(state.content)
			}
		}
	}
	sort.Strings(p.result.Paths)
	sort.Strings(p.result.Created)
	sort.Strings(p.result.Modified)
	sort.Strings(p.result.Deleted)
}

func (p *mutatePlanner) recordTextOperation(index int, op MutateOperation, state *mutateFileState, matchCount, anchorLine int) error {
	assertions, err := verifyAssertions(index, op, state)
	if err != nil {
		return err
	}
	if strings.TrimSpace(op.Type) == "replace" {
		if p.result.StartLines == nil {
			p.result.StartLines = make([]int, p.totalOps)
		}
		p.result.StartLines[index-1] = anchorLine
	}
	p.result.OperationResults = append(p.result.OperationResults, MutateOperationResult{
		Index:        index,
		Type:         op.Type,
		Path:         filepath.ToSlash(state.displayPath),
		ResolvedPath: filepath.ToSlash(p.resolvedDisplayPath(state.path)),
		MatchCount:   matchCount,
		FileHash:     FileContentHash(state.content),
		Assertions:   assertions,
		Context:      buildMutateContext(state.content, anchorLine),
	})
	return nil
}

func (p *mutatePlanner) recordMovedOperation(index int, op MutateOperation, state *mutateFileState) error {
	assertions, err := verifyAssertions(index, op, state)
	if err != nil {
		return err
	}
	p.result.OperationResults = append(p.result.OperationResults, MutateOperationResult{
		Index:        index,
		Type:         op.Type,
		From:         filepath.ToSlash(op.From),
		To:           filepath.ToSlash(op.To),
		Path:         filepath.ToSlash(state.displayPath),
		ResolvedPath: filepath.ToSlash(p.resolvedDisplayPath(state.path)),
		FileHash:     FileContentHash(state.content),
		Assertions:   assertions,
		Context:      buildMutateContext(state.content, 1),
	})
	return nil
}
