package delegation

import (
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// cloneWithWebSearchOnto clones base and adds web_search. It is a plain tool
// that does not depend on delegation, so every cloned path gets it.
func cloneWithWebSearchOnto(base *tool.Registry, deps DelegateDeps) *tool.Registry {
	cloned := base.Clone()
	if deps.Searcher != nil {
		cloned.Register(builtin.NewWebSearchTool(deps.Searcher))
	}
	return cloned
}

// cloneWithWebSearch clones the base registry and adds web_search.
func cloneWithWebSearch(deps DelegateDeps) *tool.Registry {
	return cloneWithWebSearchOnto(deps.BaseRegistry, deps)
}

// VisionSubAgentAvailable reports whether the vision sub-agent tool is
// registered: sub-agent delegation must be enabled and an image store must be
// provided. It does not depend on a per-profile vision model assignment,
// because an unset assignment inherits the profile default model.
func VisionSubAgentAvailable(enabled bool, imageStore *agent.ImageStore) bool {
	return enabled && imageStore != nil
}

// BuildDelegateRegistry assembles the active registry for a run, cloning the base registry
// and registering advisor, delegation, and specialized sub-agent tools when enabled.
func BuildDelegateRegistry(deps DelegateDeps) (*tool.Registry, error) {
	if !deps.SubAgentCfg.Enabled && !deps.AdvisorCfg.Enabled {
		if deps.Searcher == nil {
			return deps.BaseRegistry, nil
		}
		return cloneWithWebSearch(deps), nil
	}

	cloned := cloneWithWebSearch(deps)

	advisorForChild, err := buildAdvisorTools(cloned, deps)
	if err != nil {
		return nil, err
	}

	if !deps.SubAgentCfg.Enabled {
		return cloned, nil
	}

	subAgentDeps := buildSubAgentDeps(deps, advisorForChild)

	// Register the follow_up tool.
	cloned.Register(FollowUpToolDef(NewFollowUpHandler(subAgentDeps)))

	// Build a model resolver for specialized tools to use per-type model aliases.
	modelResolver := buildModelResolver(deps)

	// Register a specialized tool for each agent type.
	// Skip research agent when no search backend is configured.
	// Skip vision agent when its tool prerequisites are unavailable.
	specializedDeps := SpecializedToolDeps{
		SubAgentHandlerDeps:         subAgentDeps,
		ModelResolver:               modelResolver,
		ImageStore:                  deps.ImageStore,
		AgentModels:                 deps.Config.Models.Effective.SubAgents,
		DefaultModel:                deps.Config.Models.Effective.DefaultModel,
		CurrentEffectiveAssignments: deps.CurrentEffectiveModelAssignments,
	}
	cloned.Register(SubAgentToolDef(specializedDeps, specializedExclusions(deps)))

	return cloned, nil
}

// buildSubAgentDeps projects deps into the handler dependencies shared by the
// follow_up tool and specialized sub-agents. It applies the defaults for the
// active controller, child events, supervisor, and session store, and clones
// the base registry with web_search for child ParentReg.
func buildSubAgentDeps(deps DelegateDeps, advisorForChild func(string) (tool.ToolDef, bool)) SubAgentHandlerDeps {
	if deps.ActiveController == nil {
		deps.ActiveController = NewActiveController()
	}
	if deps.ChildEvents == nil {
		deps.ChildEvents = deps.Events
	}
	if deps.Supervisor == nil {
		deps.Supervisor = NewSupervisor(SupervisorOptions{
			MaxParallel: max(deps.SubAgentCfg.MaxParallel, 1),
			Controller:  deps.ActiveController,
		})
	}

	mt := deps.MaxTokens
	store := deps.SessionStore
	if store == nil {
		store = NewSessionStore()
	}

	// extendedBase is used as ParentReg for child agents.
	// fetch_url is always present (via Builtins). Conditionally add web_search.
	extendedBase := cloneWithWebSearchOnto(deps.BaseRegistry, deps)

	subAgentDeps := SubAgentHandlerDeps{
		Provider:              deps.Provider,
		ParentReg:             extendedBase,
		SubAgentCfg:           deps.SubAgentCfg,
		Events:                deps.ChildEvents,
		Runner:                agent.NewRunner(),
		WorkDir:               deps.WorkDir,
		HomeDir:               deps.HomeDir,
		SessionID:             deps.SessionID,
		ProjectContextConfig:  deps.Config.ProjectContext,
		ResolvedModel:         deps.ResolvedModel,
		MaxTokens:             &mt,
		StreamingPreferred:    deps.StreamingPreferred,
		TraceLogger:           deps.TraceLogger,
		Diagnostics:           deps.Diagnostics,
		SessionStore:          store,
		ActiveController:      deps.ActiveController,
		Supervisor:            deps.Supervisor,
		GroupScope:            deps.GroupScope,
		AsyncSubAgents:        deps.AsyncSubAgents,
		ExtraAllowedTools:     deps.ExtraAllowedTools,
		UsageRecorder:         deps.UsageRecorder,
		SandboxTmpDir:         deps.SandboxTmpDir,
		SandboxEnabled:        deps.SandboxEnabled,
		SandboxWritableMounts: deps.SandboxWritableMounts,
		SessionDate:           deps.SessionDate,
		Sandbox:               deps.Sandbox,
		ModeGetter:            deps.ModeGetter,
		CacheKeyStore:         deps.CacheKeyStore,
		CacheBaseline:         deps.CacheBaseline,
		MaxParallelTools:      deps.Config.Limits.MaxParallelTools,
		ExecutorConfig:        deps.ExecutorConfig,
		ContextManagement:     deps.Config.ContextManagement,
		AdvisorForChild:       advisorForChild,
		AdvisorSubAgentBudget: deps.AdvisorCfg.MaxUsesPerSubAgent,
		LSPEnabled:            deps.Config.LSP.Enabled && len(deps.Config.LSP.Servers) > 0,
		Config:                deps.Config,
		ResolveModel:          deps.ResolveModel,
		ProviderFactory:       deps.ProviderFactory,
		CompactionTargets:     NewCompactionFallbackTargets(),
		CurrentEffective:      deps.CurrentEffectiveModelAssignments,
		HostGitOptions:        deps.HostGitOptions,
		RecordWorktreeBranch:  deps.RecordWorktreeBranch,
	}
	ensureSupervisor(&subAgentDeps)
	return subAgentDeps
}

// specializedExclusions lists the specialized agent types whose prerequisites
// are unavailable for this registry build.
func specializedExclusions(deps DelegateDeps) []AgentType {
	var excludeTypes []AgentType
	if deps.Searcher == nil {
		excludeTypes = append(excludeTypes, AgentTypeResearch)
	}
	if !VisionSubAgentAvailable(deps.SubAgentCfg.Enabled, deps.ImageStore) {
		excludeTypes = append(excludeTypes, AgentTypeVision)
	}
	return excludeTypes
}
