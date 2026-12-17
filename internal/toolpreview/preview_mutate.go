package toolpreview

import (
	"encoding/json"
	"fmt"
	"strings"
)

type patchPreviewMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

func buildPatchMoves(moves []patchPreviewMove) []PatchMove {
	previewMoves := make([]PatchMove, 0, len(moves))
	for _, move := range moves {
		previewMoves = append(previewMoves, PatchMove(move))
	}
	return previewMoves
}

type mutatePreviewPayload struct {
	Created           []string                `json:"created"`
	Modified          []string                `json:"modified"`
	Deleted           []string                `json:"deleted"`
	Moved             []patchPreviewMove      `json:"moved"`
	StartLines        []int                   `json:"start_lines"`
	OperationResults  []mutatePreviewOpResult `json:"operation_results"`
	OperationsApplied int                     `json:"operations_applied"`
	OperationsFailed  int                     `json:"operations_failed"`
}

type mutatePreviewOpResult struct {
	Index      int `json:"index"`
	MatchCount int `json:"match_count"`
}

// buildMutatePreview constructs a Preview for the mutate tool by
// combining raw input arguments (to know operation details) with the result
// JSON (to know applied/failed counts and affected files).
func buildMutatePreview(arguments map[string]any, result string) Preview {
	preview := Preview{Kind: KindMutate}

	var (
		rawIndices []int
		rawCount   int
	)
	if ops, ok := arguments["operations"].([]any); ok {
		rawCount = len(ops)
		preview.MutateOperations = make([]MutateOperation, 0, len(ops))
		for i, rawOp := range ops {
			opMap, ok := rawOp.(map[string]any)
			if !ok {
				continue
			}
			op := MutateOperation{
				Type: getMapString(opMap, "type"),
				Path: getMapString(opMap, "path"),
				From: getMapString(opMap, "from"),
				To:   getMapString(opMap, "to"),
			}
			if content, ok := opMap["content"].(string); ok {
				op.Content = content
			}
			if oldString, ok := opMap["old_string"].(string); ok {
				op.OldString = oldString
			}
			if newString, ok := opMap["new_string"].(string); ok {
				op.NewString = newString
			}
			preview.MutateOperations = append(preview.MutateOperations, op)
			rawIndices = append(rawIndices, i)
		}
	}

	if strings.TrimSpace(result) == "" {
		return preview
	}

	var payload mutatePreviewPayload
	if err := json.Unmarshal([]byte(result), &payload); err != nil {
		return preview
	}

	preview.PatchAdded = payload.Created
	preview.PatchModified = payload.Modified
	preview.PatchDeleted = payload.Deleted
	preview.PatchMoved = buildPatchMoves(payload.Moved)
	preview.HunksApplied = payload.OperationsApplied
	preview.HunksFailed = payload.OperationsFailed
	applyMutateOperationMetadata(preview.MutateOperations, rawIndices, rawCount, payload)
	return preview
}

// applyMutateOperationMetadata copies per-operation result metadata onto the
// rendered operations. Result entries carry raw 1-based operation indices, so
// they align through rawIndices even when non-map arguments were skipped.
func applyMutateOperationMetadata(ops []MutateOperation, rawIndices []int, rawCount int, payload mutatePreviewPayload) {
	if payload.OperationsFailed == 0 && len(payload.StartLines) == rawCount {
		for j, rawIndex := range rawIndices {
			ops[j].StartLine = payload.StartLines[rawIndex]
		}
	}
	if len(payload.OperationResults) == 0 {
		return
	}
	for _, result := range payload.OperationResults {
		for j, rawIndex := range rawIndices {
			if result.Index == rawIndex+1 {
				ops[j].MatchCount = result.MatchCount
			}
		}
	}
}

func getMapString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return v
	}
	if v, ok := m[key]; ok {
		return fmt.Sprintf("%v", v)
	}
	return ""
}
