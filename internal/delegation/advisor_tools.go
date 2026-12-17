package delegation

import (
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/diagnostics"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/usagestats"
)

// advisorRuntime holds the resolved advisor provider, model, and configuration.
type advisorRuntime struct {
	provider               provider.Provider
	model                  provider.ResolvedModel
	events                 output.EventSink
	recorder               *usagestats.Recorder
	diagnostics            *diagnostics.Writer
	workDir                string
	pathPolicy             tool.PathPolicy
	cacheKey               string
	maxTokens              *int
	reductionTriggerTokens int
	transportSession       string
	parentTransportSession string
}

// newAdvisorRuntime resolves the advisor model and provider, returning the runtime
// state needed to mint advisor tool definitions. It contains the resolution logic
// from registerAdvisorTool up to and including cache-key resolution.
func newAdvisorRuntime(deps DelegateDeps) (advisorRuntime, error) {
	advisorAlias := strings.TrimSpace(deps.Config.Models.Effective.Advisor)
	if advisorAlias == "" {
		advisorAlias = strings.TrimSpace(deps.Config.Models.Effective.DefaultModel)
	}
	advisorResolved, err := deps.ResolveModel(advisorAlias)
	if err != nil {
		return advisorRuntime{}, fmt.Errorf("resolve advisor model %q: %w", advisorAlias, err)
	}
	if deps.AdvisorCfg.Timeout != nil {
		advisorResolved.ProviderConfig.Timeout = *deps.AdvisorCfg.Timeout
	}
	advisorProvider, err := resolveToolProvider(deps.Provider, deps.ResolvedModel, advisorResolved, deps.ProviderFactory, deps.SessionID)
	if err != nil {
		return advisorRuntime{}, fmt.Errorf("build advisor provider for %q: %w", advisorAlias, err)
	}
	advisorPolicy := tool.NewPathPolicy(deps.WorkDir, deps.Config.Paths).WithExtraRoots(deps.ExecutorConfig.ExtraRoots())

	return advisorRuntime{
		provider:               advisorProvider,
		model:                  advisorResolved,
		events:                 deps.Events,
		recorder:               deps.UsageRecorder,
		diagnostics:            deps.Diagnostics,
		workDir:                deps.WorkDir,
		pathPolicy:             advisorPolicy,
		cacheKey:               resolveAdvisorCacheKey(deps.CacheKeyStore),
		maxTokens:              deps.AdvisorCfg.MaxTokens,
		reductionTriggerTokens: deps.AdvisorCfg.ContextReductionThresholdTokens,
	}, nil
}

// toolDef mints a tool definition for the advisor bound to a specific budget,
// state, and pending-investigation source. A nil pending source leaves the
// handler unguarded, which is how child advisors are built.
func (r advisorRuntime) toolDef(maxUses int, state *advisor.SharedState, pendingInvestigations func() []string) tool.ToolDef {
	return advisor.ToolDef(advisor.NewHandler(advisor.HandlerDeps{
		Provider: r.provider,
		Model:    r.model,
		Events:   r.events,
		Config: advisor.Config{
			MaxUsesPerRun:                   maxUses,
			MaxTokens:                       r.maxTokens,
			ContextReductionThresholdTokens: r.reductionTriggerTokens,
		},
		UsageRecorder:          r.recorder,
		Diagnostics:            r.diagnostics,
		WorkDir:                r.workDir,
		PathPolicy:             &r.pathPolicy,
		CacheKey:               r.cacheKey,
		SharedState:            state,
		PendingInvestigations:  pendingInvestigations,
		TransportSession:       r.transportSession,
		ParentTransportSession: r.parentTransportSession,
	}))
}

// advisorPendingInvestigations returns the source that refuses top-level
// advisor calls while investigation sub-agents are pending. Both async
// sub-agents and a supervisor are required: exec runs block on every child, and
// without a supervisor there is no pending list to read.
func advisorPendingInvestigations(deps DelegateDeps) func() []string {
	if deps.Supervisor == nil || !deps.AsyncSubAgents {
		return nil
	}
	supervisor := deps.Supervisor
	return func() []string {
		pending := supervisor.Pending()
		labels := make([]string, 0, len(pending))
		for _, subAgent := range pending {
			if BlocksAdvisor(AgentType(subAgent.AgentType)) {
				labels = append(labels, subAgent.AgentType+" "+subAgent.AgentID)
			}
		}
		return labels
	}
}

// resolveAdvisorCacheKey returns the advisor's cache key from store when
// provided, falling back to a freshly minted key when store is nil or fails
// to mint one.
func resolveAdvisorCacheKey(store *CacheKeyStore) string {
	return cacheKeyOrMint(store, cacheKeyAgentTypeAdvisor)
}

// buildAdvisorTools registers parent and child advisor tools when enabled,
// returning an advisorForChild factory if child advisor access is configured.
func buildAdvisorTools(cloned *tool.Registry, deps DelegateDeps) (func(string) (tool.ToolDef, bool), error) {
	if !deps.AdvisorCfg.Enabled {
		return nil, nil
	}
	advRuntime, err := newAdvisorRuntime(deps)
	if err != nil {
		return nil, err
	}
	if deps.SessionID != "" {
		advRuntime.transportSession = deps.SessionID + "-advisor"
		advRuntime.parentTransportSession = deps.SessionID
	}
	cloned.Register(advRuntime.toolDef(deps.AdvisorCfg.MaxUsesPerRun, deps.AdvisorState, advisorPendingInvestigations(deps)))

	if deps.AdvisorBudgetStore == nil {
		return nil, nil
	}
	advisorForChild := func(agentID string) (tool.ToolDef, bool) {
		if agentID == "" {
			return tool.ToolDef{}, false
		}
		state := deps.AdvisorBudgetStore.StateFor(agentID)
		childEvents := deps.ChildEvents
		if childEvents == nil {
			childEvents = deps.Events
		}
		scopedEvents := withAgentScope(agentID, "", childEvents)
		scopedRuntime := advRuntime
		scopedRuntime.events = scopedEvents
		// Sub-agent advisors share one transport session, separate from the
		// parent advisor's. A child call therefore never retires the parent
		// advisor's pooled transport process, and the number of advisor
		// processes stays bounded no matter how many children run.
		if deps.SessionID != "" {
			scopedRuntime.transportSession = deps.SessionID + "-subagent-advisor"
		}
		// Child advisors stay unguarded: a child cannot nest a sub-agent, so
		// no pending list of its own can apply.
		return scopedRuntime.toolDef(deps.AdvisorCfg.MaxUsesPerSubAgent, state, nil), true
	}
	return advisorForChild, nil
}
