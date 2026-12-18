package delegation

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

// SpecializedToolDeps holds dependencies shared by all specialized delegate tools.
// It embeds SubAgentHandlerDeps and adds a ModelResolver for per-type model resolution.
type SpecializedToolDeps struct {
	SubAgentHandlerDeps
	ModelResolver func(alias string) (provider.Provider, provider.ResolvedModel, error)
	// ImageStore provides image lookup for the vision sub-agent tool.
	ImageStore *agent.ImageStore
	// AgentModels maps agent type to an optional model alias override.
	AgentModels map[string]string
	// DefaultModel is the selected profile's fallback model alias.
	DefaultModel string
	// CurrentEffectiveAssignments, when non-nil, supplies the session's live
	// effective model assignments at spawn time, so a sub-agent spawned after a
	// mid-run profile switch uses the new profile's sub-agent aliases and default
	// model. It is read once per resolveModel call. When nil, AgentModels and
	// DefaultModel are used as captured at registry-build time.
	CurrentEffectiveAssignments func() config.EffectiveModelAssignments
}

// specializedDescription returns a short description for each agent type.
func specializedDescription(t AgentType) string {
	switch t {
	case AgentTypeExplore:
		return "Spawn a read-only exploration sub-agent to navigate the codebase and locate files, symbols, or patterns."
	case AgentTypeResearch:
		return "Spawn a research sub-agent to gather and synthesize information from the codebase or web."
	case AgentTypeCode:
		return "Spawn a coding sub-agent to implement a scoped change, run tests, and report results."
	case AgentTypeDocumentor:
		return "Spawn a documentation sub-agent to write or update documentation files (Markdown, READMEs, user and internals docs) in an isolated worktree."
	case AgentTypeEvaluate:
		return "Spawn an analysis sub-agent to evaluate a scoped sub-problem and produce a structured recommendation."
	case AgentTypeSanityCheck:
		return "Spawn a verification sub-agent to run tests, lint, or build checks and report pass/fail results."
	case AgentTypeReview:
		return "Spawn a review sub-agent to examine code changes for bugs, regressions, missing tests, or plan adherence."
	case AgentTypeVision:
		return "Spawn a vision sub-agent to analyze an image. The sub-agent receives the image directly and describes or answers questions about it. After the initial call, use follow_up with the returned agent_id to ask additional questions about the same image; the image is re-sent on every follow-up request."
	default:
		return "Spawn a specialized sub-agent."
	}
}

// contextFromDescription is the context_from schema description shared by the
// sub_agent and follow_up tools.
const contextFromDescription = "Optional IDs (child-N) of sub-agents whose results you have already received. The receiver gets each agent's complete responses verbatim in order, with the follow-up requests between them and the IDs they reference; use this instead of restating them. The first reference to an agent sends its whole history; a later reference to the same receiver sends only runs started since its earlier copy. A pending or undelivered run, or an agent with no complete response, is rejected; a latest run that failed, was partial, or was cancelled is included with a warning. Total size is capped."

// contextFromSchema is the optional context_from property: an array of agent
// ID strings.
func contextFromSchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"items":       map[string]any{"type": "string"},
		"description": contextFromDescription,
	}
}

// SubAgentToolDef returns a unified ToolDef for all sub-agent types with a type enum parameter.
// It accepts structured task fields: type, objective, context, deliverable, constraints,
// success_criteria, and checks, an optional context_from list of earlier sub-agent IDs,
// an optional worktree_from source agent ID, and optionally image_id. Vision requires image_id.
func SubAgentToolDef(deps SpecializedToolDeps, excludeTypes []AgentType) tool.ToolDef {
	excluded := make(map[AgentType]bool, len(excludeTypes))
	for _, t := range excludeTypes {
		excluded[t] = true
	}

	var enumValues []any
	var typeDescriptionParts []string
	for _, agentType := range AllAgentTypes() {
		if !excluded[agentType] {
			enumValues = append(enumValues, string(agentType))
			typeDescriptionParts = append(typeDescriptionParts, fmt.Sprintf("%s: %s", agentType, specializedDescription(agentType)))
		}
	}

	typeDescription := strings.Join(typeDescriptionParts, " | ")

	properties := map[string]any{
		"type": map[string]any{
			"type":        "string",
			"enum":        enumValues,
			"description": typeDescription,
		},
		"objective": map[string]any{
			"type":        "string",
			"description": "The single outcome this child must achieve.",
		},
		"context": map[string]any{
			"type":        "string",
			"description": "Relevant paths, symbols, excerpts and background: why this task exists, how it fits the caller's larger plan, decisions already made and approaches ruled out. The child cannot see the caller's conversation and will not otherwise learn any of this.",
		},
		"deliverable": map[string]any{
			"type":        "string",
			"description": "The exact artifact or answer to return, and its shape.",
		},
		"constraints": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Boundaries, preserved behaviour, allowed scope, prohibited actions.",
		},
		"success_criteria": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Observable conditions for completion.",
		},
		"checks": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Applicable commands or validations to run.",
		},
		"image_id": map[string]any{
			"type":        "string",
			"description": "Required when type is \"vision\". The image ID to examine (e.g. 'img-1'). Shown in the image placeholder in the conversation.",
		},
		"context_from":  contextFromSchema(),
		"worktree_from": worktreeFromSchema(),
	}
	properties["group"] = map[string]any{
		"type":        "string",
		"description": "Optional conversation-unique group name. In async sessions, calls sharing a name in one assistant response deliver together after all finish, failures included. Use a name not reserved in earlier responses; omit for independent delivery.",
	}

	return tool.ToolDef{
		Name:        SubAgentToolName,
		Description: "Spawn a specialized sub-agent of the given type; see the type parameter for what each type does.",
		ParameterSchema: map[string]any{
			"type":       "object",
			"properties": properties,
			"required":   []any{"type", "objective", "context", "deliverable", "constraints", "success_criteria", "checks"},
		},
		Handler: newSubAgentDispatchHandler(deps, excluded),
	}
}

// newSubAgentDispatchHandler returns a handler that routes to the appropriate
// sub-agent handler based on the type parameter.
func newSubAgentDispatchHandler(deps SpecializedToolDeps, excluded map[AgentType]bool) func(ctx context.Context, input map[string]any) (any, error) {
	ensureSupervisor(&deps.SubAgentHandlerDeps)
	handlers := make(map[AgentType]func(ctx context.Context, input map[string]any) (any, error))
	for _, agentType := range AllAgentTypes() {
		if excluded[agentType] {
			continue
		}
		if agentType == AgentTypeVision {
			handlers[agentType] = newVisionHandler(deps)
			continue
		}
		handlers[agentType] = newSpecializedHandler(agentType, deps)
	}

	return func(ctx context.Context, input map[string]any) (any, error) {
		rawType, _ := input["type"].(string)
		rawType = strings.TrimSpace(rawType)
		if rawType == "" {
			return nil, tool.WithModelGuidance(errors.New("sub_agent: type is required and must be non-empty"))
		}

		if !ValidAgentType(rawType) {
			validTypes := availableAgentTypeNames(excluded)
			return nil, tool.WithModelGuidance(fmt.Errorf("sub_agent: unknown or unavailable type %q; valid types: %s", rawType, strings.Join(validTypes, ", ")))
		}

		agentType := AgentType(rawType)
		if excluded[agentType] {
			validTypes := availableAgentTypeNames(excluded)
			return nil, tool.WithModelGuidance(fmt.Errorf("sub_agent: type %q is unavailable; valid types: %s", rawType, strings.Join(validTypes, ", ")))
		}

		if agentType == AgentTypeVision {
			imageID, _ := input["image_id"].(string)
			imageID = strings.TrimSpace(imageID)
			if imageID == "" {
				return nil, tool.WithModelGuidance(errors.New("sub_agent: type is \"vision\" but image_id is missing or empty"))
			}
		}
		return handlers[agentType](ctx, input)
	}
}

// availableAgentTypeNames returns the string names of all agent types not in
// excluded, in AllAgentTypes order.
func availableAgentTypeNames(excluded map[AgentType]bool) []string {
	validTypes := make([]string, 0, len(AllAgentTypes())-len(excluded))
	for _, t := range AllAgentTypes() {
		if !excluded[t] {
			validTypes = append(validTypes, string(t))
		}
	}
	return validTypes
}

// VisionModelAlias returns the model alias automatic image routing uses: the
// trimmed vision sub-agent assignment, else the trimmed profile default, else
// empty, which inherits the parent model.
func VisionModelAlias(effective config.EffectiveModelAssignments) string {
	if alias := strings.TrimSpace(effective.SubAgents[string(AgentTypeVision)]); alias != "" {
		return alias
	}
	return strings.TrimSpace(effective.DefaultModel)
}

// resolveModel resolves the provider and model for a specific agent type,
// applying per-type model alias overrides when configured. Effective
// assignments are read once per call, so a sub-agent spawned after a mid-run
// profile switch uses the new profile's aliases while earlier spawns keep the
// assignments captured when the registry was built.
func resolveModel(agentType AgentType, deps SpecializedToolDeps) (provider.Provider, provider.ResolvedModel, error) {
	if deps.ModelResolver == nil {
		return deps.Provider, deps.ResolvedModel, nil
	}
	agentModels, defaultModel := deps.AgentModels, deps.DefaultModel
	if deps.CurrentEffectiveAssignments != nil {
		effective := deps.CurrentEffectiveAssignments()
		agentModels, defaultModel = effective.SubAgents, effective.DefaultModel
	}
	var alias string
	if agentType == AgentTypeVision {
		// Automatic image routing must select the same route model as the tool.
		alias = VisionModelAlias(config.EffectiveModelAssignments{SubAgents: agentModels, DefaultModel: defaultModel})
	} else {
		alias = strings.TrimSpace(agentModels[string(agentType)])
		if alias == "" {
			alias = strings.TrimSpace(defaultModel)
		}
	}
	if alias == "" {
		return deps.Provider, deps.ResolvedModel, nil
	}
	p, rm, err := deps.ModelResolver(alias)
	if err != nil {
		return nil, provider.ResolvedModel{}, fmt.Errorf("%s: resolve model %q: %w", agentType, alias, err)
	}
	return p, rm, nil
}

// mergedAllowedTools combines a base allowlist with per-agent-type extra tool
// names, returning a new sorted, deduplicated slice. The base slice is not
// mutated.
func mergedAllowedTools(base, extras []string) []string {
	seen := make(map[string]struct{}, len(base)+len(extras))
	merged := make([]string, 0, len(base)+len(extras))
	for _, name := range base {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		merged = append(merged, name)
	}
	for _, name := range extras {
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		merged = append(merged, name)
	}
	slices.Sort(merged)
	return merged
}

// checkPlanModeWriteDenial returns an error if a write-capable, worktree-isolated
// agent type is attempted in plan mode.
func checkPlanModeWriteDenial(ctx context.Context, agentType AgentType) error {
	if UsesWorktree(agentType) {
		if mode, ok := ctx.Value(tool.ExecutionModeKey{}).(config.ExecutionMode); ok && mode == config.ExecutionModePlan {
			return fmt.Errorf("%s: plan mode is active; the %s sub-agent (which can mutate files) is unavailable. "+
				"Ask the user to switch to build mode, or call workflow_handoff when your plan is ready", agentType, agentType)
		}
	}
	return nil
}

func nonEmptyLines(s string) []string {
	var lines []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// resolveToolsAndModel resolves the allowed tools list and model for the agent type.
func resolveToolsAndModel(agentType AgentType, agentID string, deps SpecializedToolDeps) ([]string, provider.Provider, provider.ResolvedModel, error) {
	allowedTools := AgentAllowedTools(agentType)
	if deps.ExtraAllowedTools != nil {
		allowedTools = mergedAllowedTools(allowedTools, deps.ExtraAllowedTools[agentType])
	}

	resolvedProvider, resolvedModel, err := resolveModel(agentType, deps)
	if err != nil {
		return allowedTools, resolvedProvider, resolvedModel, err
	}
	return allowedTools, scopeProviderEvents(resolvedProvider, agentID, agentType), resolvedModel, nil
}

// buildSpecializedRun bootstraps the child request for a specialized agent.
func buildSpecializedRun(ctx context.Context, spec Spec, deps SpecializedToolDeps, resolvedProvider provider.Provider, resolvedModel provider.ResolvedModel, allowedTools []string, root bootstrapRoot) (agent.RunRequest, Limits, error) {
	handlerDeps, override := specializedBootstrapDeps(spec.AgentType, deps, resolvedProvider, resolvedModel, allowedTools, root)
	req, limits, err := BuildChildRun(ctx, handlerDeps, override, spec)
	if err != nil {
		return agent.RunRequest{}, Limits{}, fmt.Errorf("%s: build child run: %w", spec.AgentType, err)
	}
	return req, limits, nil
}

func markResultPersisted(result *tool.ExecutionResult) {
	if dr, ok := result.Value.(Result); ok {
		dr.persisted = true
		result.Value = dr
	}
}

func specializedBootstrapDeps(agentType AgentType, deps SpecializedToolDeps, resolvedProvider provider.Provider, resolvedModel provider.ResolvedModel, allowedTools []string, root bootstrapRoot) (SubAgentHandlerDeps, ChildBootstrapOverrides) {
	handlerDeps := deps.SubAgentHandlerDeps
	traceRoot := handlerDeps.WorkDir
	handlerDeps.WorkDir = root.workDir(agentType, handlerDeps.WorkDir)
	return handlerDeps, ChildBootstrapOverrides{
		AgentType:     agentType,
		AllowedTools:  allowedTools,
		Provider:      resolvedProvider,
		ResolvedModel: resolvedModel,
		ProjectRoot:   traceRoot,
	}
}

// parseBriefAndWorktreeFrom parses the structured brief and resolves an
// explicit worktree_from source; group and mode checks still run first.
func parseBriefAndWorktreeFrom(ctx context.Context, deps SpecializedToolDeps, agentType AgentType, input map[string]any) (structuredBrief, *BorrowedWorktree, error) {
	brief, err := parseStructuredBrief(string(agentType), input)
	if err != nil {
		return structuredBrief{}, nil, tool.WithModelGuidance(err)
	}
	worktreeFrom, err := resolveOptionalWorktreeFrom(ctx, deps, agentType, input)
	if err != nil {
		return structuredBrief{}, nil, err
	}
	return brief, worktreeFrom, nil
}

// newSpecializedHandler returns a handler for the given agent type.
// It uses the per-type system prompt and allowed-tool list, leaving other
// delegation parameters at their configured defaults.
func newSpecializedHandler(agentType AgentType, deps SpecializedToolDeps) func(ctx context.Context, input map[string]any) (any, error) {
	ensureSupervisor(&deps.SubAgentHandlerDeps)
	return func(ctx context.Context, input map[string]any) (any, error) {
		if err := requireGroupScope(deps.SubAgentHandlerDeps, input); err != nil {
			return nil, err
		}
		if err := checkPlanModeWriteDenial(ctx, agentType); err != nil {
			return nil, err
		}

		brief, worktreeFrom, err := parseBriefAndWorktreeFrom(ctx, deps, agentType, input)
		if err != nil {
			return nil, err
		}

		task := assembleTaskContent(brief)

		agentID := agent.DelegationAgentIDFrom(ctx)
		if agentID == "" {
			agentID, err = deps.Supervisor.mintAgentID()
			if err != nil {
				return nil, childSetupError(err)
			}
		}
		callID, _ := ctx.Value(tool.ExecutionCallIDKey{}).(string)
		spec := Spec{
			Task:         task,
			Objective:    brief.Objective,
			AgentType:    agentType,
			SystemPrompt: AgentSystemPrompt(agentType),
			ParentCallID: callID,
			BatchID:      agent.ToolBatchIDFrom(ctx),
			AgentID:      agentID,
			WorktreeFrom: worktreeFrom,
		}

		allowedTools, resolvedProvider, resolvedModel, err := resolveToolsAndModel(agentType, agentID, deps)
		if err != nil {
			emitDelegateFailed(deps.Events, spec, agentType, err.Error())
			return nil, childSetupError(err)
		}

		// Validate context_from before any feasibility check or dispatch, so a
		// rejected reference never creates a worktree or starts a child.
		inherited, contextFrom, delivery, err := prepareInheritedContext(ctx, deps.SubAgentHandlerDeps, inheritedParams{
			toolName: SubAgentToolName,
			batchID:  spec.BatchID,
			input:    input,
			model:    resolvedModel,
		})
		if err != nil {
			return nil, err
		}
		spec.InheritedContext = inherited
		spec.RunContextFrom = contextFrom
		spec.inherited = inheritedDispatch{delivered: delivery}

		advisorAvailable := slices.Contains(allowedTools, advisor.ToolName) && deps.AdvisorForChild != nil
		lspAvailable := deps.LSPEnabled && slices.Contains(allowedTools, "lsp_definitions")
		spec.SystemSuffix = AgentSystemSuffix(agentType, advisorAvailable, lspAvailable)
		spec.AdvisorBudget = effectiveAdvisorBudget(advisorAvailable, deps.AdvisorSubAgentBudget)

		plan := &delegatePlan{}
		if UsesWorktree(agentType) {
			if err := checkCodeWorktreeFeasibleHost(ctx, deps.WorkDir, deps.HostGitOptions); err != nil {
				err = fmt.Errorf("%s: %w", agentType, err)
				emitDelegateFailed(deps.Events, spec, agentType, err.Error())
				return nil, childSetupError(err)
			}
			plan.provision = func(childCtx context.Context, plan *delegatePlan) error {
				return provisionCodePlan(childCtx, plan, spec, deps, resolvedProvider, resolvedModel, allowedTools)
			}
		} else {
			plan.provision = func(childCtx context.Context, plan *delegatePlan) error {
				req, limits, err := buildSpecializedRun(childCtx, spec, deps, resolvedProvider, resolvedModel, allowedTools, bootstrapRoot{borrowed: spec.WorktreeFrom})
				if err != nil {
					return err
				}
				plan.req = req
				plan.limits = limits
				spec.Limits = limits
				return nil
			}
		}
		plan.modelAlias = resolvedModel.Alias
		plan.group = groupInput(input)
		result, err := runRegisteredDelegate(ctx, deps, spec, plan, string(agentType), func(result tool.ExecutionResult) tool.ExecutionResult {
			if dr, ok := result.Value.(Result); ok {
				dr.AdvisorBudget = spec.AdvisorBudget
				result.Value = dr
			}
			return result
		})
		if err != nil {
			return nil, err
		}
		return result, nil
	}
}
