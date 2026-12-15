package delegation

import (
	"context"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/advisor"
	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

// resolveModelFunc returns a DelegateDeps.ResolveModel backed by a real,
// throwaway provider.Resolver against cfg, for tests that need
// BuildDelegateRegistry's advisor/sub-agent model resolution paths to work
// end-to-end rather than nil-panic.
func resolveModelFunc(cfg config.Config) func(string) (provider.ResolvedModel, error) {
	resolver := provider.NewResolver(provider.ResolverOptions{})
	return func(alias string) (provider.ResolvedModel, error) {
		return resolver.Resolve(context.Background(), cfg, alias)
	}
}

func advisorTestConfig() config.Config {
	return config.Config{
		Providers: map[string]config.ProviderConfig{
			"testprov": {
				Type:    config.ProviderTypeOpenAICompat,
				BaseURL: "http://example.invalid",
				Timeout: config.MustDuration("180s"),
			},
		},
		Models: config.ModelsConfig{
			Effective: config.EffectiveModelAssignments{Advisor: "advisor"},
			Definitions: map[string]config.ModelConfig{
				"advisor": {
					Provider: "testprov",
					ID:       "advisor-model",
					Advanced: config.AdvancedConfig{
						Limits: config.AdvancedLimitsConfig{
							ContextWindow:   8192,
							MaxOutputTokens: 1024,
						},
					},
				},
			},
		},
	}
}

func callAdvisorHandler(t *testing.T, reg *tool.Registry) {
	t.Helper()
	def, ok := reg.Get(advisor.ToolName)
	if !ok {
		t.Fatal("advisor tool not registered")
	}
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "hi"},
	})
	if _, err := def.Handler(ctx, map[string]any{"question": "test"}); err != nil {
		t.Fatalf("advisor handler() error = %v", err)
	}
}

func TestBuildDelegateRegistryChildFactoryKeepsParentSessionSeparateFromCacheKey(t *testing.T) {
	t.Parallel()
	const parentSessionID = "parent-session-id"
	childProvider := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "child result"}, FinishReason: "stop"},
	}}
	var factorySessionID string
	providerFactory := func(_ provider.ResolvedModel, sessionID string) (provider.Provider, error) {
		factorySessionID = sessionID
		return childProvider, nil
	}

	cfg := advisorTestConfig()
	cfg.Models.Effective.DefaultModel = "advisor"
	deps := DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: true, MaxFollowUps: 1},
		Provider:     childProvider,
		Events:       output.NoopSink{},
		WorkDir:      t.TempDir(),
		HomeDir:      t.TempDir(),
		SessionID:    parentSessionID,
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:       1024,
		Config:          cfg,
		ResolveModel:    resolveModelFunc(cfg),
		ProviderFactory: providerFactory,
		CacheKeyStore:   NewCacheKeyStore(),
		Sandbox:         tool.Unsandboxed{},
	}

	registry, err := BuildDelegateRegistry(deps)
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}
	def, ok := registry.Get(SubAgentToolName)
	if !ok {
		t.Fatal("sub_agent tool not registered")
	}
	if _, err := def.Handler(context.Background(), subAgentTask(AgentTypeExplore, "inspect the codebase")); err != nil {
		t.Fatalf("sub_agent handler() error = %v", err)
	}

	if factorySessionID != parentSessionID {
		t.Errorf("ProviderFactory session ID = %q, want parent %q", factorySessionID, parentSessionID)
	}
	if len(childProvider.requests) != 1 {
		t.Fatalf("captured %d child provider requests, want 1", len(childProvider.requests))
	}
	childCacheKey := childProvider.requests[0].PromptCacheKey
	if childCacheKey == "" {
		t.Fatal("child PromptCacheKey is empty, want separately allocated key")
	}
	if childCacheKey == parentSessionID {
		t.Fatalf("child PromptCacheKey = parent SessionID %q, want separate scope", childCacheKey)
	}
}

func TestBuildDelegateRegistryResolvesSubAgentModelFromLiveEffectiveAssignments(t *testing.T) {
	t.Parallel()
	childProvider := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "child result"}, FinishReason: "stop"},
	}}
	cfg := advisorTestConfig()
	cfg.Models.Effective.SubAgents = map[string]string{string(AgentTypeExplore): "first-explore"}
	cfg.Models.Definitions["first-explore"] = config.ModelConfig{
		Provider: "testprov",
		ID:       "first-model",
		Advanced: config.AdvancedConfig{Limits: config.AdvancedLimitsConfig{ContextWindow: 8192, MaxOutputTokens: 1024}},
	}
	cfg.Models.Definitions["second-explore"] = config.ModelConfig{
		Provider: "testprov",
		ID:       "second-model",
		Advanced: config.AdvancedConfig{Limits: config.AdvancedLimitsConfig{ContextWindow: 8192, MaxOutputTokens: 1024}},
	}
	resolve := resolveModelFunc(cfg)

	var resolvedAliases []string
	secondProfile := false
	deps := DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: true, MaxFollowUps: 1},
		Provider:     childProvider,
		Events:       output.NoopSink{},
		WorkDir:      t.TempDir(),
		HomeDir:      t.TempDir(),
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens: 1024,
		Config:    cfg,
		ResolveModel: func(alias string) (provider.ResolvedModel, error) {
			resolvedAliases = append(resolvedAliases, alias)
			return resolve(alias)
		},
		ProviderFactory: func(provider.ResolvedModel, string) (provider.Provider, error) { return childProvider, nil },
		CacheKeyStore:   NewCacheKeyStore(),
		Sandbox:         tool.Unsandboxed{},
		CurrentEffectiveModelAssignments: func() config.EffectiveModelAssignments {
			if secondProfile {
				return config.EffectiveModelAssignments{
					SubAgents:    map[string]string{string(AgentTypeExplore): "second-explore"},
					DefaultModel: "second-default",
				}
			}
			return config.EffectiveModelAssignments{
				SubAgents:    map[string]string{string(AgentTypeExplore): "first-explore"},
				DefaultModel: "first-default",
			}
		},
	}

	registry, err := BuildDelegateRegistry(deps)
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}
	// Simulate a profile switch after the registry was built; the next spawn
	// must resolve from the live assignments, not the build-time snapshot.
	secondProfile = true
	def, ok := registry.Get(SubAgentToolName)
	if !ok {
		t.Fatal("sub_agent tool not registered")
	}
	if _, err := def.Handler(context.Background(), subAgentTask(AgentTypeExplore, "inspect the codebase")); err != nil {
		t.Fatalf("sub_agent handler() error = %v", err)
	}
	if want := []string{"second-explore"}; !reflect.DeepEqual(resolvedAliases, want) {
		t.Fatalf("resolved aliases = %v, want %v from the live effective assignments", resolvedAliases, want)
	}
}

func TestBuildDelegateRegistryDisablesChildLSPGuidanceWithoutServers(t *testing.T) {
	t.Parallel()
	for _, servers := range []map[string]config.LSPServerConfig{nil, {}} {
		t.Run("enabled LSP without configured servers", func(t *testing.T) {
			fake := &fakeProvider{responses: []provider.ChatResponse{
				{Message: provider.Message{Content: "child result"}, FinishReason: "stop"},
			}}
			sessions := NewSessionStore()
			deps := DelegateDeps{
				BaseRegistry: tool.NewRegistry(),
				SubAgentCfg:  config.SubAgentConfig{Enabled: true, MaxFollowUps: 1},
				Provider:     fake, Events: output.NoopSink{}, WorkDir: t.TempDir(), HomeDir: t.TempDir(),
				ResolvedModel: provider.ResolvedModel{EffectiveLimits: provider.EffectiveLimits{ContextWindow: 32768, MaxOutputTokens: 1024}},
				MaxTokens:     1024, Config: config.Config{LSP: config.LSPConfig{Enabled: true, Servers: servers}},
				Sandbox: tool.Unsandboxed{}, SessionStore: sessions,
			}
			registry, err := BuildDelegateRegistry(deps)
			if err != nil {
				t.Fatalf("BuildDelegateRegistry() error = %v", err)
			}
			def, ok := registry.Get(SubAgentToolName)
			if !ok {
				t.Fatal("sub_agent tool not registered")
			}
			result, err := def.Handler(context.Background(), subAgentTask("explore", "inspect the codebase"))
			if err != nil {
				t.Fatalf("sub_agent handler() error = %v", err)
			}
			delegationResult, ok := result.(tool.ExecutionResult)
			if !ok {
				t.Fatalf("sub_agent result = %T, want tool.ExecutionResult", result)
			}
			childResult, ok := delegationResult.Value.(Result)
			if !ok {
				t.Fatalf("delegation result value = %T, want delegation.Result", delegationResult.Value)
			}
			session, ok := sessions.Get(childResult.AgentID)
			if !ok {
				t.Fatalf("child session for agent %q not saved", childResult.AgentID)
			}
			if strings.Contains(session.Request.Prompt.PromptOverrides.SystemSuffix, "## Code intelligence (LSP)") {
				t.Fatalf("child system suffix = %q, want no LSP guidance", session.Request.Prompt.PromptOverrides.SystemSuffix)
			}
		})
	}
}

func TestBuildDelegateRegistryParentAdvisorUsesScopedTransportSession(t *testing.T) {
	t.Parallel()
	const parentSessionID = "parent-session-id"
	prov := &fakeProvider{responses: []provider.ChatResponse{{Message: provider.Message{Content: "ok"}, FinishReason: "stop"}}}
	cfg := advisorTestConfig()
	reg, err := BuildDelegateRegistry(DelegateDeps{
		BaseRegistry:    tool.NewRegistry(),
		AdvisorCfg:      config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 1},
		Provider:        prov,
		ProviderFactory: func(provider.ResolvedModel, string) (provider.Provider, error) { return prov, nil },
		Events:          output.NoopSink{}, WorkDir: "/tmp/work", SessionID: parentSessionID,
		ResolvedModel: provider.ResolvedModel{ProviderAlias: "testprov", EffectiveProviderType: config.ProviderTypeOpenAICompat},
		Config:        cfg, ResolveModel: resolveModelFunc(cfg),
	})
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}
	callAdvisorHandler(t, reg)
	if len(prov.requests) != 1 {
		t.Fatalf("captured %d requests, want 1", len(prov.requests))
	}
	if got := prov.requests[0].TransportSession; got != parentSessionID+"-advisor" {
		t.Errorf("advisor TransportSession = %q, want %q", got, parentSessionID+"-advisor")
	}
	if got := prov.requests[0].ParentTransportSession; got != parentSessionID {
		t.Errorf("advisor ParentTransportSession = %q, want %q", got, parentSessionID)
	}
}

func TestBuildAdvisorToolsChildRuntimeScopesTransportAndEvents(t *testing.T) {
	t.Parallel()
	const parentSessionID = "parent-session-id"
	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "ok"}, FinishReason: "stop"},
	}}
	cfg := advisorTestConfig()
	var events []output.Event
	deps := DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		AdvisorCfg: config.AdvisorConfig{
			Enabled:            true,
			MaxUsesPerRun:      1,
			MaxUsesPerSubAgent: 1,
		},
		Provider:           prov,
		ProviderFactory:    func(provider.ResolvedModel, string) (provider.Provider, error) { return prov, nil },
		WorkDir:            "/tmp/work",
		SessionID:          parentSessionID,
		Events:             output.SinkFunc(func(event output.Event) { events = append(events, event) }),
		Config:             cfg,
		ResolveModel:       resolveModelFunc(cfg),
		AdvisorBudgetStore: NewAdvisorBudgetStore(),
	}

	factory, err := buildAdvisorTools(tool.NewRegistry(), deps)
	if err != nil {
		t.Fatalf("buildAdvisorTools() error = %v", err)
	}
	if factory == nil {
		t.Fatal("buildAdvisorTools() returned nil child factory")
	}
	childDef, ok := factory("child-agent")
	if !ok {
		t.Fatal("child advisor tool was not created")
	}
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "hi"},
	})
	if _, err := childDef.Handler(ctx, map[string]any{"question": "child question"}); err != nil {
		t.Fatalf("child advisor handler() error = %v", err)
	}

	if len(prov.requests) != 1 {
		t.Fatalf("captured %d child requests, want 1", len(prov.requests))
	}
	if want := parentSessionID + "-subagent-advisor"; prov.requests[0].TransportSession != want {
		t.Errorf("child advisor TransportSession = %q, want %q", prov.requests[0].TransportSession, want)
	}
	if got := prov.requests[0].ParentTransportSession; got != parentSessionID {
		t.Errorf("child advisor ParentTransportSession = %q, want %q", got, parentSessionID)
	}
	var started output.Event
	for _, event := range events {
		if event.Type == output.EventTypeAdvisorStarted {
			started = event
			break
		}
	}
	if started.Scope.AgentID != "child-agent" {
		t.Errorf("child advisor event scope = %q, want child-agent", started.Scope.AgentID)
	}
}

func TestBuildAdvisorToolsChildAdvisorTransportSessionSharedByChildren(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		sessionID  string
		wantParent string
		wantChild  string
	}{
		{
			name:       "session scoped",
			sessionID:  "parent-session-id",
			wantParent: "parent-session-id-advisor",
			wantChild:  "parent-session-id-subagent-advisor",
		},
		{
			name:      "no parent session",
			sessionID: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prov := &fakeProvider{responses: []provider.ChatResponse{
				{Message: provider.Message{Content: "ok"}, FinishReason: "stop"},
			}}
			cfg := advisorTestConfig()
			deps := DelegateDeps{
				BaseRegistry: tool.NewRegistry(),
				AdvisorCfg: config.AdvisorConfig{
					Enabled:            true,
					MaxUsesPerRun:      1,
					MaxUsesPerSubAgent: 1,
				},
				Provider:           prov,
				ProviderFactory:    func(provider.ResolvedModel, string) (provider.Provider, error) { return prov, nil },
				Events:             output.NoopSink{},
				WorkDir:            "/tmp/work",
				SessionID:          tc.sessionID,
				Config:             cfg,
				ResolveModel:       resolveModelFunc(cfg),
				AdvisorBudgetStore: NewAdvisorBudgetStore(),
			}

			reg := tool.NewRegistry()
			factory, err := buildAdvisorTools(reg, deps)
			if err != nil {
				t.Fatalf("buildAdvisorTools() error = %v", err)
			}
			if factory == nil {
				t.Fatal("buildAdvisorTools() returned nil child factory")
			}
			parentDef, ok := reg.Get(advisor.ToolName)
			if !ok {
				t.Fatal("parent advisor tool not registered")
			}

			names := []string{"parent"}
			defs := []tool.ToolDef{parentDef}
			for _, agentID := range []string{"child-a", "child-b"} {
				childDef, ok := factory(agentID)
				if !ok {
					t.Fatalf("child advisor tool for %q was not created", agentID)
				}
				names = append(names, "child advisor "+agentID)
				defs = append(defs, childDef)
			}

			ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
				{Role: provider.MessageRoleUser, Content: "hi"},
			})
			for i, def := range defs {
				if _, err := def.Handler(ctx, map[string]any{"question": "how?"}); err != nil {
					t.Fatalf("%s handler() error = %v", names[i], err)
				}
			}
			if len(prov.requests) != len(defs) {
				t.Fatalf("captured %d requests, want %d", len(prov.requests), len(defs))
			}

			wantSessions := []string{tc.wantParent, tc.wantChild, tc.wantChild}
			for i, want := range wantSessions {
				if got := prov.requests[i].TransportSession; got != want {
					t.Errorf("%s TransportSession = %q, want %q", names[i], got, want)
				}
				if got := prov.requests[i].ParentTransportSession; got != tc.sessionID {
					t.Errorf("%s ParentTransportSession = %q, want %q", names[i], got, tc.sessionID)
				}
			}
		})
	}
}

// TestNewAdvisorRuntimeAppliesExecutorConfigExtraRoots proves the advisor path
// policy carries the extra roots supplied through ExecutorConfig, canonicalized
// against the advisor's own working directory.
func TestNewAdvisorRuntimeAppliesExecutorConfigExtraRoots(t *testing.T) {
	t.Parallel()
	cfg := advisorTestConfig()
	workDir := t.TempDir()
	extra := t.TempDir()
	extraResolved, err := filepath.EvalSymlinks(extra)
	if err != nil {
		t.Fatalf("resolve extra root: %v", err)
	}
	runtime, err := newAdvisorRuntime(DelegateDeps{
		Config:         cfg,
		ResolveModel:   resolveModelFunc(cfg),
		WorkDir:        workDir,
		ExecutorConfig: tool.ExecutorConfigFromConfig(config.Config{}).WithExtraRoots([]string{extra}),
		ProviderFactory: func(provider.ResolvedModel, string) (provider.Provider, error) {
			return &fakeProvider{}, nil
		},
	})
	if err != nil {
		t.Fatalf("newAdvisorRuntime() error = %v", err)
	}
	if got := runtime.pathPolicy.ExtraRoots(); len(got) != 1 || got[0] != extraResolved {
		t.Fatalf("advisor path policy ExtraRoots() = %q, want [%q]", got, extraResolved)
	}
}

func TestBuildDelegateRegistryAdvisorCacheKeyStableAcrossCalls(t *testing.T) {
	t.Parallel()
	store := NewCacheKeyStore()
	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "ok"}, FinishReason: "stop"},
	}}
	providerFactory := func(provider.ResolvedModel, string) (provider.Provider, error) { return prov, nil }

	deps := DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 5},
		Provider:     prov,
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:       256,
		Config:          advisorTestConfig(),
		ResolveModel:    resolveModelFunc(advisorTestConfig()),
		ProviderFactory: providerFactory,
		CacheKeyStore:   store,
	}

	reg1, err := BuildDelegateRegistry(deps)
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() call 1 error = %v", err)
	}
	reg2, err := BuildDelegateRegistry(deps)
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() call 2 error = %v", err)
	}

	callAdvisorHandler(t, reg1)
	callAdvisorHandler(t, reg2)

	if len(prov.requests) != 2 {
		t.Fatalf("captured %d requests, want 2", len(prov.requests))
	}
	if prov.requests[0].PromptCacheKey == "" {
		t.Fatal("first request PromptCacheKey is empty, want a minted key")
	}
	if prov.requests[0].PromptCacheKey != prov.requests[1].PromptCacheKey {
		t.Errorf("advisor PromptCacheKey differs across BuildDelegateRegistry calls sharing a CacheKeyStore: %q vs %q",
			prov.requests[0].PromptCacheKey, prov.requests[1].PromptCacheKey)
	}
}

func TestBuildDelegateRegistryAdvisorFallsBackToProfileDefault(t *testing.T) {
	t.Parallel()
	cfg := advisorTestConfig()
	cfg.Models.Effective.Advisor = ""
	cfg.Models.Effective.DefaultModel = "profile-default"
	cfg.Models.Definitions["profile-default"] = config.ModelConfig{
		Provider: "testprov",
		ID:       "profile-default-model",
		Advanced: config.AdvancedConfig{Limits: config.AdvancedLimitsConfig{ContextWindow: 8192, MaxOutputTokens: 1024}},
	}

	var captured provider.ResolvedModel
	_, err := BuildDelegateRegistry(DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 1},
		Provider:     &fakeProvider{},
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:    256,
		Config:       cfg,
		ResolveModel: resolveModelFunc(cfg),
		ProviderFactory: func(model provider.ResolvedModel, _ string) (provider.Provider, error) {
			captured = model
			return &fakeProvider{}, nil
		},
	})
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}
	if captured.Alias != "profile-default" || captured.BackendModelID != "profile-default-model" {
		t.Fatalf("advisor resolved model = alias %q, backend %q, want profile-default/profile-default-model", captured.Alias, captured.BackendModelID)
	}
}

func TestBuildDelegateRegistryAdvisorNamedProfileFallsBackToProfileDefault(t *testing.T) {
	t.Parallel()
	cfg := advisorTestConfig()
	cfg.Models.Effective.ProfileName = "named"
	cfg.Models.Effective.Advisor = ""
	cfg.Models.Effective.DefaultModel = "named-profile-default"
	cfg.Models.Definitions["named-profile-default"] = config.ModelConfig{
		Provider: "testprov",
		ID:       "named-profile-default-model",
		Advanced: config.AdvancedConfig{Limits: config.AdvancedLimitsConfig{ContextWindow: 8192, MaxOutputTokens: 1024}},
	}

	var captured provider.ResolvedModel
	_, err := BuildDelegateRegistry(DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 1},
		Provider:     &fakeProvider{},
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:    256,
		Config:       cfg,
		ResolveModel: resolveModelFunc(cfg),
		ProviderFactory: func(model provider.ResolvedModel, _ string) (provider.Provider, error) {
			captured = model
			return &fakeProvider{}, nil
		},
	})
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}
	if captured.Alias != "named-profile-default" || captured.BackendModelID != "named-profile-default-model" {
		t.Fatalf("advisor resolved model = alias %q, backend %q, want named-profile-default/named-profile-default-model", captured.Alias, captured.BackendModelID)
	}
}

func TestBuildDelegateRegistryAdvisorProfileDefaultResolverError(t *testing.T) {
	t.Parallel()
	cfg := advisorTestConfig()
	cfg.Models.Effective.Advisor = ""
	cfg.Models.Effective.DefaultModel = "missing-profile-default"
	_, err := BuildDelegateRegistry(DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 1},
		Provider:     &fakeProvider{},
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		MaxTokens:    256,
		Config:       cfg,
		ResolveModel: resolveModelFunc(cfg),
	})
	if err == nil {
		t.Fatal("expected profile default resolution error")
	}
	if !strings.Contains(err.Error(), "missing-profile-default") || !strings.Contains(err.Error(), "model alias") {
		t.Fatalf("error = %q, want profile default alias and resolver detail", err)
	}
}

func TestBuildDelegateRegistryVisionRegistrationMatchesAvailability(t *testing.T) {
	t.Parallel()
	store := agent.NewImageStore(t.TempDir())
	tests := []struct {
		name    string
		enabled bool
		store   *agent.ImageStore
		want    bool
	}{
		{name: "delegation enabled and image store present", enabled: true, store: store, want: true},
		{name: "delegation enabled without image store", enabled: true, want: false},
		{name: "delegation disabled with image store", enabled: false, store: store, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := advisorTestConfig()
			cfg.Models.Effective.DefaultModel = "advisor"
			cfg.Models.Effective.SubAgents = map[string]string{string(AgentTypeVision): ""}
			reg, err := BuildDelegateRegistry(DelegateDeps{
				BaseRegistry: tool.NewRegistry(),
				SubAgentCfg:  config.SubAgentConfig{Enabled: tt.enabled, MaxFollowUps: 100},
				Provider:     &fakeProvider{},
				Events:       output.NoopSink{},
				WorkDir:      "/tmp/work",
				MaxTokens:    256,
				Config:       cfg,
				ImageStore:   tt.store,
			})
			if err != nil {
				t.Fatalf("BuildDelegateRegistry() error = %v", err)
			}
			registered := false
			if def, ok := reg.Get(SubAgentToolName); ok {
				props, _ := def.ParameterSchema["properties"].(map[string]any)
				typeProp, _ := props["type"].(map[string]any)
				enum, _ := typeProp["enum"].([]any)
				for _, value := range enum {
					if value == string(AgentTypeVision) {
						registered = true
					}
				}
			}
			if registered != tt.want {
				t.Fatalf("vision offered by sub_agent schema = %t, want %t", registered, tt.want)
			}
			if available := VisionSubAgentAvailable(tt.enabled, tt.store); available != registered {
				t.Fatalf("VisionSubAgentAvailable() = %t, registration = %t", available, registered)
			}
		})
	}
}

func TestBuildDelegateRegistryAdvisorBudgetPersistsAcrossCallsViaAdvisorState(t *testing.T) {
	t.Parallel()
	state := advisor.NewSharedState()
	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "ok"}, FinishReason: "stop"},
	}}
	providerFactory := func(provider.ResolvedModel, string) (provider.Provider, error) { return prov, nil }

	deps := DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 1},
		Provider:     prov,
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:       256,
		Config:          advisorTestConfig(),
		ResolveModel:    resolveModelFunc(advisorTestConfig()),
		ProviderFactory: providerFactory,
		AdvisorState:    state,
	}

	// Simulate two turns: BuildDelegateRegistry runs once per turn, each time
	// building a fresh advisor handler, but both share the process-lifetime
	// AdvisorState.
	reg1, err := BuildDelegateRegistry(deps)
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() call 1 error = %v", err)
	}
	reg2, err := BuildDelegateRegistry(deps)
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() call 2 error = %v", err)
	}

	callAdvisorHandler(t, reg1)

	def, ok := reg2.Get(advisor.ToolName)
	if !ok {
		t.Fatal("advisor tool not registered on reg2")
	}
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "hi"},
	})
	got, err := def.Handler(ctx, map[string]any{"question": "test"})
	if err != nil {
		t.Fatalf("second-turn advisor handler() error = %v", err)
	}

	want := advisor.BudgetExhaustedMessage(1, 1)
	if got != want {
		t.Fatalf("second-turn handler() = %#v, want %q (budget should persist across turns via AdvisorState)", got, want)
	}
	if len(prov.requests) != 1 {
		t.Fatalf("captured %d provider requests, want 1", len(prov.requests))
	}
}

func TestBuildDelegateRegistryAdvisorCacheKeyFallsBackWhenStoreNil(t *testing.T) {
	t.Parallel()
	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "ok"}, FinishReason: "stop"},
	}}

	reg, err := BuildDelegateRegistry(DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 5},
		Provider:     prov,
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:    256,
		Config:       advisorTestConfig(),
		ResolveModel: resolveModelFunc(advisorTestConfig()),
	})
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}

	callAdvisorHandler(t, reg)

	if len(prov.requests) != 1 {
		t.Fatalf("captured %d requests, want 1", len(prov.requests))
	}
	if prov.requests[0].PromptCacheKey == "" {
		t.Fatal("PromptCacheKey is empty, want a freshly minted key when CacheKeyStore is nil")
	}
}

func TestBuildDelegateRegistryAppliesAdvisorTimeout(t *testing.T) {
	t.Parallel()
	// Build a minimal config that allows model resolution to succeed without
	// making any real HTTP calls (limits are fully configured).
	cfg := config.Config{
		Providers: map[string]config.ProviderConfig{
			"testprov": {
				Type:    config.ProviderTypeOpenAICompat,
				BaseURL: "http://example.invalid",
				Timeout: config.MustDuration("180s"),
			},
		},
		Models: config.ModelsConfig{
			Effective: config.EffectiveModelAssignments{Advisor: "advisor"},
			Definitions: map[string]config.ModelConfig{
				"advisor": {
					Provider: "testprov",
					ID:       "advisor-model",
					Advanced: config.AdvancedConfig{
						Limits: config.AdvancedLimitsConfig{
							ContextWindow:   8192,
							MaxOutputTokens: 1024,
						},
					},
				},
			},
		},
	}

	timeout300s := config.MustDuration("300s")
	timeout5s := config.MustDuration("5s")

	tests := []struct {
		name          string
		advisorCfg    config.AdvisorConfig
		wantTimeout   config.Duration
		parentTimeout config.Duration
	}{
		{
			name: "default timeout is applied",
			advisorCfg: config.AdvisorConfig{
				Enabled:       true,
				MaxUsesPerRun: 1,
				Timeout:       nil,
			},
			wantTimeout:   config.MustDuration("180s"),
			parentTimeout: timeout5s,
		},
		{
			name: "explicit override is applied",
			advisorCfg: config.AdvisorConfig{
				Enabled:       true,
				MaxUsesPerRun: 1,
				Timeout:       &timeout300s,
			},
			wantTimeout:   timeout300s,
			parentTimeout: timeout5s,
		},
		{
			name: "primary model timeout is left untouched",
			advisorCfg: config.AdvisorConfig{
				Enabled:       true,
				MaxUsesPerRun: 1,
				Timeout:       nil,
			},
			wantTimeout:   config.MustDuration("180s"),
			parentTimeout: timeout5s,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var captured provider.ResolvedModel
			providerFactory := func(m provider.ResolvedModel, _ string) (provider.Provider, error) {
				captured = m
				return &fakeProvider{}, nil
			}

			parentResolved := provider.ResolvedModel{
				ProviderAlias:         "testprov",
				EffectiveProviderType: config.ProviderTypeOpenAICompat,
				ProviderConfig: config.ProviderConfig{
					Timeout: tt.parentTimeout,
				},
			}
			originalParentTimeout := parentResolved.ProviderConfig.Timeout

			_, err := BuildDelegateRegistry(DelegateDeps{
				BaseRegistry:    tool.NewRegistry(),
				SubAgentCfg:     config.SubAgentConfig{Enabled: false},
				AdvisorCfg:      tt.advisorCfg,
				Provider:        &fakeProvider{},
				Events:          output.NoopSink{},
				WorkDir:         "/tmp/work",
				ResolvedModel:   parentResolved,
				MaxTokens:       256,
				Config:          cfg,
				ResolveModel:    resolveModelFunc(cfg),
				ProviderFactory: providerFactory,
			})
			if err != nil {
				t.Fatalf("BuildDelegateRegistry() error = %v", err)
			}

			if captured.ProviderConfig.Timeout != tt.wantTimeout {
				t.Errorf("captured provider Timeout = %v, want %v", captured.ProviderConfig.Timeout.Duration(), tt.wantTimeout.Duration())
			}

			if parentResolved.ProviderConfig.Timeout != originalParentTimeout {
				t.Errorf("parent ResolvedModel.ProviderConfig.Timeout was mutated: got %v, want %v",
					parentResolved.ProviderConfig.Timeout.Duration(), originalParentTimeout.Duration())
			}
		})
	}
}

func TestBuildDelegateRegistryRegistersAdvisorSchemaWithQuestionAndFiles(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Providers: map[string]config.ProviderConfig{
			"testprov": {
				Type:    config.ProviderTypeOpenAICompat,
				BaseURL: "http://example.invalid",
				Timeout: config.MustDuration("180s"),
			},
		},
		Models: config.ModelsConfig{
			Effective: config.EffectiveModelAssignments{Advisor: "advisor"},
			Definitions: map[string]config.ModelConfig{
				"advisor": {
					Provider: "testprov",
					ID:       "advisor-model",
					Advanced: config.AdvancedConfig{
						Limits: config.AdvancedLimitsConfig{
							ContextWindow:   8192,
							MaxOutputTokens: 1024,
						},
					},
				},
			},
		},
	}

	reg, err := BuildDelegateRegistry(DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 1},
		Provider:     &fakeProvider{},
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:    256,
		Config:       cfg,
		ResolveModel: resolveModelFunc(cfg),
	})
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}

	def, ok := reg.Get("advisor")
	if !ok {
		t.Fatal("advisor tool not registered")
	}
	props, ok := def.ParameterSchema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("properties = %T, want map[string]any", def.ParameterSchema["properties"])
	}
	if _, ok := props["question"]; !ok {
		t.Fatal("registered advisor schema missing question property")
	}
	if _, ok := props["files"]; !ok {
		t.Fatal("registered advisor schema missing files property")
	}
}

func TestBuildDelegateRegistryAdvisorNotRegisteredWhenDisabled(t *testing.T) {
	t.Parallel()
	reg, err := BuildDelegateRegistry(DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: false},
		Provider:     &fakeProvider{},
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens: 256,
		Config:    advisorTestConfig(),
	})
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}
	if _, ok := reg.Get(advisor.ToolName); ok {
		t.Fatal("advisor tool registered when disabled")
	}
}

func TestBuildDelegateRegistryAdvisorUsesConfigMaxUsesPerRun(t *testing.T) {
	t.Parallel()
	state := advisor.NewSharedState()
	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "ok"}, FinishReason: "stop"},
	}}
	providerFactory := func(provider.ResolvedModel, string) (provider.Provider, error) { return prov, nil }

	deps := DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 100},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 2},
		Provider:     prov,
		Events:       output.NoopSink{},
		WorkDir:      "/tmp/work",
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:       256,
		Config:          advisorTestConfig(),
		ResolveModel:    resolveModelFunc(advisorTestConfig()),
		ProviderFactory: providerFactory,
		AdvisorState:    state,
	}

	reg, err := BuildDelegateRegistry(deps)
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}

	def, ok := reg.Get(advisor.ToolName)
	if !ok {
		t.Fatal("advisor tool not registered")
	}

	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "hi"},
	})

	callAdvisorHandler(t, reg)
	callAdvisorHandler(t, reg)

	def, ok = reg.Get(advisor.ToolName)
	if !ok {
		t.Fatal("advisor tool not registered on third call")
	}

	got, err := def.Handler(ctx, map[string]any{"question": "test"})
	if err != nil {
		t.Fatalf("third call handler() error = %v", err)
	}

	want := advisor.BudgetExhaustedMessage(2, 2)
	if got != want {
		t.Fatalf("third call handler() = %#v, want %q (MaxUsesPerRun=2 from config)", got, want)
	}
}

func TestBuildChildRunCarriesSessionDate(t *testing.T) {
	t.Parallel()

	testTime := time.Date(2026, 9, 13, 10, 30, 0, 0, time.UTC)
	sessionDate := prompt.NewSessionDate(testTime)

	maxTokens := 1000
	req, _, err := BuildChildRun(context.Background(), SubAgentHandlerDeps{
		Provider:       stubProvider{},
		ParentReg:      tool.NewRegistry(),
		WorkDir:        "/tmp/work",
		HomeDir:        "/home/user",
		SessionDate:    sessionDate,
		SubAgentCfg:    config.SubAgentConfig{Enabled: true},
		Events:         output.NoopSink{},
		Runner:         agent.NewRunner(),
		ResolvedModel:  provider.ResolvedModel{BackendModelID: "test-model"},
		MaxTokens:      &maxTokens,
		SandboxEnabled: false,
		Sandbox:        tool.Unsandboxed{},
	}, ChildBootstrapOverrides{
		AgentType:     AgentTypeCode,
		AllowedTools:  []string{},
		Provider:      stubProvider{},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "test-model"},
	}, Spec{
		AgentID: "test-agent",
		Task:    "test task",
	})
	if err != nil {
		t.Fatalf("BuildChildRun error = %v", err)
	}

	if !reflect.DeepEqual(req.Prompt.SessionDate, sessionDate) {
		t.Errorf("req.Prompt.SessionDate = %v, want %v", req.Prompt.SessionDate, sessionDate)
	}
}

// seedPendingSubAgents registers unstarted job states so Supervisor.Pending
// reports them without running a child.
func seedPendingSubAgents(t *testing.T, supervisor *Supervisor, jobs ...ChildJob) {
	t.Helper()
	supervisor.mu.Lock()
	defer supervisor.mu.Unlock()
	for _, job := range jobs {
		supervisor.jobs[job.AgentID] = &jobState{job: job}
	}
}

// advisorGuardDeps builds the minimum DelegateDeps for exercising the advisor
// tool's pending-investigation guard.
func advisorGuardDeps(t *testing.T, prov provider.Provider) DelegateDeps {
	t.Helper()
	cfg := advisorTestConfig()
	return DelegateDeps{
		BaseRegistry: tool.NewRegistry(),
		SubAgentCfg:  config.SubAgentConfig{Enabled: false, MaxFollowUps: 1},
		AdvisorCfg:   config.AdvisorConfig{Enabled: true, MaxUsesPerRun: 3},
		Provider:     prov,
		Events:       output.NoopSink{},
		WorkDir:      t.TempDir(),
		ResolvedModel: provider.ResolvedModel{
			ProviderAlias:         "testprov",
			EffectiveProviderType: config.ProviderTypeOpenAICompat,
		},
		MaxTokens:    256,
		Config:       cfg,
		ResolveModel: resolveModelFunc(cfg),
	}
}

func callRegisteredAdvisor(t *testing.T, reg *tool.Registry) any {
	t.Helper()
	def, ok := reg.Get(advisor.ToolName)
	if !ok {
		t.Fatal("advisor tool not registered")
	}
	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "hi"},
	})
	got, err := def.Handler(ctx, map[string]any{"question": "test"})
	if err != nil {
		t.Fatalf("advisor handler() error = %v", err)
	}
	return got
}

func TestBuildDelegateRegistryAdvisorGuardFollowsPendingInvestigations(t *testing.T) {
	t.Parallel()

	pendingExplore := []ChildJob{{AgentID: "abc123", AgentType: AgentTypeExplore}}
	cases := []struct {
		name        string
		supervisor  bool
		async       bool
		pending     []ChildJob
		wantRefused bool
	}{
		{
			name:        "async supervisor with pending explore refuses",
			supervisor:  true,
			async:       true,
			pending:     pendingExplore,
			wantRefused: true,
		},
		{
			name:       "async supervisor with only pending code allows",
			supervisor: true,
			async:      true,
			pending:    []ChildJob{{AgentID: "abc123", AgentType: AgentTypeCode}},
		},
		{
			name:       "async supervisor with nothing pending allows",
			supervisor: true,
			async:      true,
		},
		{
			name:    "nil supervisor allows",
			async:   true,
			pending: pendingExplore,
		},
		{
			name:       "blocking mode allows",
			supervisor: true,
			pending:    pendingExplore,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			prov := &fakeProvider{responses: []provider.ChatResponse{
				{Message: provider.Message{Content: "ok"}, FinishReason: "stop"},
			}}
			deps := advisorGuardDeps(t, prov)
			deps.AsyncSubAgents = tc.async
			if tc.supervisor {
				deps.Supervisor = NewSupervisor(SupervisorOptions{MaxParallel: 1})
				seedPendingSubAgents(t, deps.Supervisor, tc.pending...)
			}

			reg, err := BuildDelegateRegistry(deps)
			if err != nil {
				t.Fatalf("BuildDelegateRegistry() error = %v", err)
			}

			got := callRegisteredAdvisor(t, reg)
			if tc.wantRefused {
				want := advisor.PendingInvestigationsMessage([]string{"explore abc123"})
				if got != want {
					t.Fatalf("advisor result = %#v, want refusal %q", got, want)
				}
				if len(prov.requests) != 0 {
					t.Fatalf("provider calls = %d, want 0", len(prov.requests))
				}
				return
			}
			if got != "ok" {
				t.Fatalf("advisor result = %#v, want %q", got, "ok")
			}
			if len(prov.requests) != 1 {
				t.Fatalf("provider calls = %d, want 1", len(prov.requests))
			}
		})
	}
}

func TestBuildAdvisorToolsChildAdvisorIgnoresPendingInvestigations(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "child ok"}, FinishReason: "stop"},
	}}
	deps := advisorGuardDeps(t, prov)
	deps.AsyncSubAgents = true
	deps.Supervisor = NewSupervisor(SupervisorOptions{MaxParallel: 1})
	seedPendingSubAgents(t, deps.Supervisor, ChildJob{AgentID: "abc123", AgentType: AgentTypeExplore})
	deps.AdvisorBudgetStore = NewAdvisorBudgetStore()
	deps.AdvisorCfg.MaxUsesPerSubAgent = 1

	reg := tool.NewRegistry()
	advisorForChild, err := buildAdvisorTools(reg, deps)
	if err != nil {
		t.Fatalf("buildAdvisorTools() error = %v", err)
	}
	if advisorForChild == nil {
		t.Fatal("child advisor factory missing")
	}
	def, ok := advisorForChild("child-agent")
	if !ok {
		t.Fatal("child advisor tool not built")
	}

	ctx := agent.WithConversationSnapshot(context.Background(), []provider.Message{
		{Role: provider.MessageRoleUser, Content: "hi"},
	})
	got, err := def.Handler(ctx, map[string]any{"question": "test"})
	if err != nil {
		t.Fatalf("child advisor handler() error = %v", err)
	}
	if got != "child ok" {
		t.Fatalf("child advisor result = %#v, want %q", got, "child ok")
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(prov.requests))
	}
}

// waitFinishedPending spins until the agent is pending with a final result.
func waitFinishedPending(t *testing.T, supervisor *Supervisor, agentID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, pending := range supervisor.Pending() {
			if pending.AgentID == agentID && pending.State == agent.SubAgentFinished {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("sub-agent %q did not reach a finished pending state", agentID)
		}
		time.Sleep(time.Millisecond)
	}
}

// TestBuildDelegateRegistryAdvisorRefusedUntilFinishedChildDelivered drives a
// real supervisor job: the advisor refuses while a finished child waits for
// delivery, then serves once the harness acknowledges the result.
func TestBuildDelegateRegistryAdvisorRefusedUntilFinishedChildDelivered(t *testing.T) {
	t.Parallel()

	prov := &fakeProvider{responses: []provider.ChatResponse{
		{Message: provider.Message{Content: "ok"}, FinishReason: "stop"},
	}}
	deps := advisorGuardDeps(t, prov)
	deps.AsyncSubAgents = true
	deps.Supervisor = NewSupervisor(SupervisorOptions{MaxParallel: 1})

	child := newFakeChild("abc123", false)
	child.job.AgentType = AgentTypeExplore
	close(child.release)
	if _, _, err := deps.Supervisor.Spawn(context.Background(), child.job); err != nil {
		t.Fatalf("Spawn() error = %v", err)
	}
	waitClosed(t, child.executed, "child execute")
	waitFinishedPending(t, deps.Supervisor, "abc123")

	reg, err := BuildDelegateRegistry(deps)
	if err != nil {
		t.Fatalf("BuildDelegateRegistry() error = %v", err)
	}

	want := advisor.PendingInvestigationsMessage([]string{"explore abc123"})
	if got := callRegisteredAdvisor(t, reg); got != want {
		t.Fatalf("advisor result = %#v, want refusal %q", got, want)
	}
	if len(prov.requests) != 0 {
		t.Fatalf("provider calls = %d, want 0", len(prov.requests))
	}

	deps.Supervisor.MarkDelivered([]string{child.job.ParentCallID})

	if got := callRegisteredAdvisor(t, reg); got != "ok" {
		t.Fatalf("advisor result after delivery = %#v, want %q", got, "ok")
	}
	if len(prov.requests) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(prov.requests))
	}
}

// TestAdvisorWaitGuidanceNamesBlockingAgentTypes ties the rendered prompt
// sentence to BlocksAdvisor: the named types must be exactly the blocking set.
func TestAdvisorWaitGuidanceNamesBlockingAgentTypes(t *testing.T) {
	t.Parallel()

	content := prompt.SystemPreambleWithAdvisor(prompt.SystemPreambleParams{
		DelegationEnabled: true,
		AsyncSubAgents:    true,
		AdvisorEnabled:    true,
		Mode:              prompt.ParentWorkflowMode(),
	}).Content

	const start = "Do not call the advisor while "
	i := strings.Index(content, start)
	if i < 0 {
		t.Fatalf("advisor wait guidance missing in %q", content)
	}
	rest := content[i+len(start):]
	const end = " sub-agents are in flight"
	j := strings.Index(rest, end)
	if j < 0 {
		t.Fatalf("advisor wait guidance does not list agent types in %q", content)
	}

	var got []string
	for index, part := range strings.Split(rest[:j], "`") {
		if index%2 == 1 {
			got = append(got, part)
		}
	}
	want := make([]string, 0, len(AllAgentTypes()))
	for _, at := range AllAgentTypes() {
		if BlocksAdvisor(at) {
			want = append(want, string(at))
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("guidance names agent types %#v, want %#v from BlocksAdvisor", got, want)
	}
}
