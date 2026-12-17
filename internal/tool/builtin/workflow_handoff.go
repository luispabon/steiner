package builtin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"github.com/luispabon/steiner/internal/tool"
)

const (
	workflowHandoffToolName        = "workflow_handoff"
	workflowHandoffMessageMaxRunes = 512
)

// workflowHandoffTargetBaseUnsafeChars are shell metacharacters rejected in
// raw targets on every platform. Backslash separates path components on
// Windows, so it is only rejected where it is not a separator.
const (
	workflowHandoffTargetBaseUnsafeChars = "!\"'$&()*;<>?[]`{|}"
	workflowHandoffTargetUnixUnsafeChars = workflowHandoffTargetBaseUnsafeChars + `\`
)

var errWorkflowHandoffTargetRequired = errors.New("workflow_handoff: target is required")

func workflowHandoffTargetUnsafeChars(goos string) string {
	if goos == "windows" {
		return workflowHandoffTargetBaseUnsafeChars
	}
	return workflowHandoffTargetUnixUnsafeChars
}

// workflowTarget describes a registered workflow target with validation constraints.
type workflowTarget struct {
	key               string   // enum value for "next" field
	label             string   // human-readable label
	allowedPathPrefix string   // required path prefix (e.g. ".steiner/plans")
	requiredFiles     []string // required files in target directory (e.g. ["overview.md", "plan.yaml"])
	promptTemplate    string   // empty means skill invocation; non-empty is a printf template for literal prompt submission
}

// workflowTargets is the registry of available workflow targets.
var workflowTargets = []workflowTarget{
	{
		key:               "implement",
		label:             "plan loop implementation",
		allowedPathPrefix: ".steiner/plans",
		requiredFiles:     []string{"overview.md", "plan.yaml"},
		promptTemplate:    "",
	},
	{
		key:               "review",
		label:             "plan loop review",
		allowedPathPrefix: ".steiner/plans",
		requiredFiles:     []string{"overview.md", "plan.yaml"},
		promptTemplate:    "",
	},
	{
		key:               "build",
		label:             "plan handoff to build",
		allowedPathPrefix: ".steiner/plans",
		requiredFiles:     []string{"plan.md"},
		promptTemplate:    "Implement the plan at %s/plan.md. It is the complete record of what was agreed — read it before making any changes.",
	},
}

// WorkflowHandoffInput is the model-facing input for the workflow_handoff tool.
type WorkflowHandoffInput struct {
	Next    string `json:"next"`
	Target  string `json:"target"`
	Message string `json:"message,omitempty"`
}

// WorkflowHandoffSchema returns the JSON schema for the workflow_handoff tool.
func WorkflowHandoffSchema() map[string]any {
	nextEnum := make([]string, len(workflowTargets))
	for i, wt := range workflowTargets {
		nextEnum[i] = wt.key
	}

	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"next": map[string]any{
				"type":        "string",
				"description": "Required. The workflow target to hand off to. implement: structured `/implement` workflow using overview.md and plan.yaml. review: structured `/review` workflow using overview.md and plan.yaml. build: direct execution of standalone plan.md in build mode, without skill discovery.",
				"enum":        nextEnum,
			},
			"target": map[string]any{
				"type":        "string",
				"description": "Required. A safe relative directory with workflow artifacts.",
			},
			"message": map[string]any{
				"type":        "string",
				"description": "Optional handoff message. Trimmed and bounded to keep the request concise.",
				"maxLength":   workflowHandoffMessageMaxRunes,
			},
		},
		"required":             []string{"next", "target"},
		"additionalProperties": false,
	}
}

// NewWorkflowHandoffTool creates the workflow_handoff built-in tool.
func NewWorkflowHandoffTool(env Env) tool.ToolDef {
	handler := typedHandler(typedHandlerOptions[WorkflowHandoffInput]{
		name: workflowHandoffToolName,
		run: func(ctx context.Context, in WorkflowHandoffInput) (any, error) {
			return runWorkflowHandoff(ctx, env, in)
		},
	})
	return tool.ToolDef{
		Name:            workflowHandoffToolName,
		Description:     "Create a workflow handoff request to transition to a different workflow with approved artifacts. Validates the target directory against configured workflow requirements.",
		ParameterSchema: WorkflowHandoffSchema(),
		Handler: func(ctx context.Context, input map[string]any) (any, error) {
			if env.PendingSubAgents != nil {
				if n := env.PendingSubAgents(); n > 0 {
					return nil, fmt.Errorf("workflow_handoff: %d sub-agent(s) are still outstanding; wait for their results or cancel them before handing off", n)
				}
			}
			return handler(ctx, input)
		},
	}
}

// runWorkflowHandoff validates a decoded handoff request and requests the
// responder's decision when interactive handling is available.
func runWorkflowHandoff(ctx context.Context, env Env, in WorkflowHandoffInput) (any, error) {
	in.Next = strings.ToLower(strings.TrimSpace(in.Next))
	in.Target = strings.TrimSpace(in.Target)
	// The truncation flag is unused: messages over the 512-rune limit are
	// truncated silently because the handoff has no field to report truncation.
	in.Message, _ = normalizeWorkflowHandoffMessage(in.Message)

	if err := validateWorkflowHandoffNext(in.Next); err != nil {
		return nil, err
	}

	wt := lookupWorkflowTarget(in.Next)
	if wt == nil {
		return nil, fmt.Errorf("workflow_handoff: unknown target %q", in.Next)
	}

	target, absTarget, err := normalizeWorkflowHandoffTarget(env.WorkDir, in.Target, wt.allowedPathPrefix)
	if err != nil {
		return nil, err
	}
	in.Target = target

	if err := validateWorkflowHandoffArtifacts(absTarget, wt.requiredFiles); err != nil {
		return nil, err
	}

	submission := ""
	if wt.promptTemplate != "" {
		submission = fmt.Sprintf(wt.promptTemplate, target)
	}

	if !env.Interactive || env.EventSink == nil || env.WorkflowHandoffResponder == nil {
		return struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		}{
			Status: "unsupported",
			Reason: "workflow handoff decision handling is unavailable in non-interactive mode",
		}, nil
	}

	response, err := env.WorkflowHandoffResponder.RequestWorkflowHandoff(ctx, tool.WorkflowHandoffRequest{
		Next:       in.Next,
		Target:     in.Target,
		Message:    in.Message,
		Submission: submission,
	})
	if err != nil {
		return nil, err
	}
	if response.Accepted {
		return tool.WorkflowHandoffAccepted{
			Transition: tool.WorkflowHandoffTransition{
				Next:    in.Next,
				Target:  in.Target,
				Message: in.Message,
			},
		}, nil
	}

	return struct {
		Status string `json:"status"`
	}{
		Status: "declined",
	}, nil
}

// lookupWorkflowTarget finds a registered target by key.
func lookupWorkflowTarget(key string) *workflowTarget {
	for i := range workflowTargets {
		if workflowTargets[i].key == key {
			return &workflowTargets[i]
		}
	}
	return nil
}

func validateWorkflowHandoffNext(next string) error {
	if lookupWorkflowTarget(next) == nil {
		keys := make([]string, len(workflowTargets))
		for i, wt := range workflowTargets {
			keys[i] = wt.key
		}
		return fmt.Errorf("workflow_handoff: next must be one of %v", keys)
	}
	return nil
}

func normalizeWorkflowHandoffTarget(workDir, raw string, prefix string) (string, string, error) {
	if raw == "" {
		return "", "", errWorkflowHandoffTargetRequired
	}
	if err := validateWorkflowHandoffTargetSafetyFor(runtime.GOOS, raw); err != nil {
		return "", "", err
	}

	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", errWorkflowHandoffTargetRequired
	}
	if filepath.IsAbs(raw) {
		return "", "", fmt.Errorf("workflow_handoff: target must be a relative %s/... directory", prefix)
	}

	// Canonical targets use slash separators on every platform so handoff
	// events and prompts carry the same relative path on Windows and Unix.
	native := filepath.Clean(raw)
	canonical := filepath.ToSlash(native)
	prefix = filepath.ToSlash(filepath.Clean(prefix))
	if canonical == "." || canonical == ".." || strings.HasPrefix(canonical, "../") {
		return "", "", fmt.Errorf("workflow_handoff: target must stay under %s", prefix)
	}
	if canonical != prefix && !strings.HasPrefix(canonical, prefix+"/") {
		return "", "", fmt.Errorf("workflow_handoff: target must be under %s", prefix)
	}

	if err := validateWorkflowHandoffTargetColonFor(runtime.GOOS, canonical); err != nil {
		return "", "", err
	}

	baseDir := strings.TrimSpace(workDir)
	if baseDir == "" {
		var err error
		baseDir, err = os.Getwd()
		if err != nil {
			return "", "", fmt.Errorf("workflow_handoff: resolve working directory: %w", err)
		}
	}

	absTarget := filepath.Clean(filepath.Join(baseDir, native))

	if err := validateWorkflowHandoffResolvedContainment(baseDir, prefix, absTarget); err != nil {
		return "", "", err
	}

	return canonical, absTarget, nil
}

// validateWorkflowHandoffResolvedContainment ensures a target that resolves
// (through symlinks) stays within the resolved allowed-prefix directory. If
// either the prefix or the target doesn't exist yet, it defers to the
// subsequent os.Stat-based checks for a cleaner "does not exist" error.
func validateWorkflowHandoffResolvedContainment(baseDir, prefix, absTarget string) error {
	resolvedPrefix, prefixErr := filepath.EvalSymlinks(filepath.Join(baseDir, prefix))
	resolvedTarget, targetErr := filepath.EvalSymlinks(absTarget)
	switch {
	case prefixErr == nil && targetErr == nil:
		relative, err := filepath.Rel(resolvedPrefix, resolvedTarget)
		if err != nil {
			return fmt.Errorf("workflow_handoff: compare resolved target: %w", err)
		}
		if relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return fmt.Errorf("workflow_handoff: target must stay under %s", prefix)
		}
	case prefixErr != nil && !os.IsNotExist(prefixErr):
		return fmt.Errorf("workflow_handoff: resolve allowed path: %w", prefixErr)
	case targetErr != nil && !os.IsNotExist(targetErr):
		return fmt.Errorf("workflow_handoff: resolve target: %w", targetErr)
	}
	return nil
}

func validateWorkflowHandoffTargetSafetyFor(goos, raw string) error {
	// Unix splits on "/" only, so a mixed target keeps failing the
	// metacharacter check below on its backslash; Windows splits on both
	// separators because it accepts either.
	separators := "/"
	if goos == "windows" {
		separators = `/\`
	}
	isSeparator := func(r rune) bool { return strings.ContainsRune(separators, r) }

	// Outer whitespace is trimmed here because the caller trims it too.
	for _, part := range strings.FieldsFunc(strings.TrimSpace(raw), isSeparator) {
		if part == ".." {
			return errors.New("workflow_handoff: target contains traversal")
		}
		// Win32 drops trailing dots and spaces from a path component, so
		// ".. ", "..." and "step-1." alias other names. A lone "." is the
		// current directory, not an alias, and filepath.Clean drops it.
		if goos == "windows" && part != "." && strings.TrimRight(part, ". ") != part {
			return errors.New("workflow_handoff: target contains a component ending in a dot or space")
		}
	}

	for _, r := range raw {
		if unicode.IsControl(r) {
			return errors.New("workflow_handoff: target contains control characters")
		}
	}
	if strings.ContainsAny(raw, workflowHandoffTargetUnsafeChars(goos)) {
		return errors.New("workflow_handoff: target contains shell metacharacters")
	}

	return nil
}

// validateWorkflowHandoffTargetColonFor rejects ':' inside a target path
// component on Windows, where the remainder of the component names an NTFS
// alternate data stream instead of a directory. It runs after the absolute and
// allowed-prefix checks so a drive-qualified target still reports those clearer
// errors, and ':' stays a legal filename character on Unix.
func validateWorkflowHandoffTargetColonFor(goos, target string) error {
	if goos != "windows" {
		return nil
	}
	isSeparator := func(r rune) bool { return r == '/' || r == '\\' }
	for _, part := range strings.FieldsFunc(target, isSeparator) {
		if strings.ContainsRune(part, ':') {
			return errors.New("workflow_handoff: target contains ':' (NTFS alternate data stream)")
		}
	}
	return nil
}

func validateWorkflowHandoffArtifacts(absTarget string, requiredFiles []string) error {
	info, err := os.Stat(absTarget)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("workflow_handoff: target %q does not exist", filepath.Base(absTarget))
		}
		return fmt.Errorf("workflow_handoff: inspect target %q: %w", absTarget, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("workflow_handoff: target %q must be a directory", absTarget)
	}

	for _, name := range requiredFiles {
		path := filepath.Join(absTarget, name)
		fileInfo, statErr := os.Stat(path)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				return fmt.Errorf("workflow_handoff: target %q is missing %s", absTarget, name)
			}
			return fmt.Errorf("workflow_handoff: inspect %s: %w", path, statErr)
		}
		if fileInfo.IsDir() {
			return fmt.Errorf("workflow_handoff: target %q has invalid %s", absTarget, name)
		}
	}

	return nil
}

func normalizeWorkflowHandoffMessage(message string) (string, bool) {
	message = strings.TrimSpace(message)
	if message == "" {
		return "", false
	}
	runes := []rune(message)
	if len(runes) <= workflowHandoffMessageMaxRunes {
		return message, false
	}
	return string(runes[:workflowHandoffMessageMaxRunes]), true
}
