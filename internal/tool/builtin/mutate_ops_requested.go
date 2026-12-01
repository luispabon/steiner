package builtin

import "strings"

// invalidOpLabel is the fixed ops_requested label for an operation whose type
// is missing, not a string, or not one of validOpTypes.
const invalidOpLabel = "invalid"

// Reasons an operation is invalid, keyed in ops_invalid. They are fixed strings
// so no model text reaches the diagnostics stream.
const (
	invalidReasonNotObject     = "not_object"
	invalidReasonTypeMissing   = "type_missing"
	invalidReasonTypeNotString = "type_not_string"
	invalidReasonTypeBlank     = "type_blank"
	invalidReasonTypeUnknown   = "type_unknown"
)

// mutateOpsRequested counts the operation types a mutate call asked for, keyed
// by the fixed labels in validOpTypes plus invalidOpLabel. It reads only type
// fields: paths, content, and other field values never reach the tool
// diagnostics stream. A nil result means operations is absent or not an array,
// so the record omits ops_requested rather than guessing.
func mutateOpsRequested(input map[string]any) map[string]int {
	ops, ok := input["operations"].([]any)
	if !ok {
		return nil
	}
	counts := make(map[string]int, len(validOpTypes)+1)
	for _, raw := range ops {
		label, _ := classifyOp(raw)
		counts[label]++
	}
	return counts
}

// mutateOpsInvalid counts the invalid operations in a mutate call by reason. It
// returns nil when operations is not an array, mirroring mutateOpsRequested,
// and an empty map when every operation is valid. The counts sum to the
// invalidOpLabel count from mutateOpsRequested.
func mutateOpsInvalid(input map[string]any) map[string]int {
	ops, ok := input["operations"].([]any)
	if !ok {
		return nil
	}
	counts := make(map[string]int)
	for _, raw := range ops {
		if _, reason := classifyOp(raw); reason != "" {
			counts[reason]++
		}
	}
	return counts
}

// classifyOp maps one raw operation to its fixed label and, when the operation
// is invalid, its reason. The requested and invalid counts both use it, so the
// label set and the reason set cannot drift apart.
func classifyOp(raw any) (label, reason string) {
	op, ok := raw.(map[string]any)
	if !ok {
		return invalidOpLabel, invalidReasonNotObject
	}
	rawType, ok := op["type"]
	if !ok || rawType == nil {
		return invalidOpLabel, invalidReasonTypeMissing
	}
	opType, ok := rawType.(string)
	if !ok {
		return invalidOpLabel, invalidReasonTypeNotString
	}
	return classifyOpType(opType)
}

// classifyOpType maps an operation type string to its fixed label. Trimming
// matches the planner's op dispatch, and only allowedFields keys pass through.
func classifyOpType(opType string) (label, reason string) {
	opType = strings.TrimSpace(opType)
	if opType == "" {
		return invalidOpLabel, invalidReasonTypeBlank
	}
	if _, ok := allowedFields[opType]; !ok {
		return invalidOpLabel, invalidReasonTypeUnknown
	}
	return opType, ""
}
