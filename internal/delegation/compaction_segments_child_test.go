package delegation

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

// compactionSegmentsPolicy is a non-default policy, so a dropped field cannot be
// mistaken for the configured value.
func compactionSegmentsPolicy() config.SegmentedCompactionPolicy {
	return config.SegmentedCompactionPolicy{MaxSegments: 3, MaxChainPercent: 25, MaxPostCompactionPercent: 40}
}

func requireCompactionSegmentsPolicy(t *testing.T, label string, got config.SegmentedCompactionPolicy) {
	t.Helper()
	if want := compactionSegmentsPolicy(); got != want {
		t.Fatalf("%s SegmentedCompaction = %+v, want %+v", label, got, want)
	}
}

// compactionSegmentsChildDeps returns handler deps whose forwarded context
// management carries the non-default segment policy.
func compactionSegmentsChildDeps(t *testing.T) SubAgentHandlerDeps {
	t.Helper()
	return compactionSegmentsChildDepsWith(t, config.ContextManagementConfig{CompactionSegments: compactionSegmentsPolicy()})
}

// compactionSegmentsChildDepsWith returns handler deps forwarding cm.
func compactionSegmentsChildDepsWith(t *testing.T, cm config.ContextManagementConfig) SubAgentHandlerDeps {
	t.Helper()
	return SubAgentHandlerDeps{
		Provider:          stubProvider{},
		ResolvedModel:     provider.ResolvedModel{BackendModelID: "child-model"},
		ParentReg:         tool.NewRegistry(tool.ToolDef{Name: "read"}),
		Sandbox:           tool.Unsandboxed{},
		WorkDir:           t.TempDir(),
		ContextManagement: cm,
	}
}

// TestBuildChildRunCarriesConfiguredCompactionSegments proves a child run
// derives its segment policy from the same context_management settings the
// parent forwards.
func TestBuildChildRunCarriesConfiguredCompactionSegments(t *testing.T) {
	t.Parallel()
	agentID := testAgentID(t, "child")
	req, _, err := BuildChildRun(context.Background(), compactionSegmentsChildDeps(t), ChildBootstrapOverrides{
		AgentType:     AgentTypeExplore,
		AllowedTools:  []string{"read"},
		Provider:      stubProvider{},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "child-model"},
	}, Spec{Task: "t", AgentID: agentID, Limits: Limits{MaxTurns: 1}})
	if err != nil {
		t.Fatalf("BuildChildRun() error = %v", err)
	}
	closeChildTraceWriter(t, agentID)
	requireCompactionSegmentsPolicy(t, "child run", req.SegmentedCompaction)
}

// TestFollowUpRunCarriesConfiguredCompactionSegments proves a follow-up run
// reads the segment policy from the handler deps of the follow-up call, not
// from the policy the session's stored request was built with.
func TestFollowUpRunCarriesConfiguredCompactionSegments(t *testing.T) {
	t.Parallel()
	agentID := testAgentID(t, "follow-up")
	// The spawn forwards no policy, so a follow-up that reuses the stored
	// request instead of reading its own deps fails this test.
	req, _, err := BuildChildRun(context.Background(), compactionSegmentsChildDepsWith(t, config.ContextManagementConfig{}), ChildBootstrapOverrides{
		AgentType:     AgentTypeExplore,
		AllowedTools:  []string{"read"},
		Provider:      stubProvider{},
		ResolvedModel: provider.ResolvedModel{BackendModelID: "child-model"},
	}, Spec{Task: "inspect code", AgentID: agentID, Limits: Limits{MaxTurns: 2}})
	if err != nil {
		t.Fatalf("BuildChildRun() error = %v", err)
	}
	closeChildTraceWriter(t, agentID)
	if req.SegmentedCompaction != (config.SegmentedCompactionPolicy{}) {
		t.Fatalf("spawned request SegmentedCompaction = %+v, want the unconfigured policy", req.SegmentedCompaction)
	}

	store := NewSessionStore()
	store.Save(&ChildSession{
		Spec:         Spec{AgentID: agentID, AgentType: AgentTypeExplore, Task: "inspect code", Limits: Limits{MaxTurns: 2}},
		Request:      req,
		Conversation: []agent.Message{{Role: agent.MessageRoleUser, Content: "inspect code"}},
		TurnCount:    1,
	})

	var captured agent.RunRequest
	deps := compactionSegmentsChildDeps(t)
	deps.SubAgentCfg = config.SubAgentConfig{MaxTurns: 5, MaxTokens: 100, MaxFollowUps: 3}
	deps.Events = noopEventSink{}
	deps.SessionStore = store
	deps.Runner = &mockRunner{runFunc: func(_ context.Context, req agent.RunRequest) (agent.RunState, error) {
		captured = req
		return successRunState(), nil
	}}
	handler := NewFollowUpHandler(deps)
	if _, err := handler(context.Background(), map[string]any{"agent_id": agentID, "message": "continue"}); err != nil {
		t.Fatalf("follow_up handler() error = %v", err)
	}
	requireCompactionSegmentsPolicy(t, "follow-up run", captured.SegmentedCompaction)
}

// TestBuildDelegateRegistryCarriesConfiguredCompactionSegments proves the
// registry forwards the config-derived policy into spawned child requests.
func TestBuildDelegateRegistryCarriesConfiguredCompactionSegments(t *testing.T) {
	t.Parallel()
	var fallbackBuilds atomic.Int32
	cfg := compactionWiringRegistryConfig()
	cfg.ContextManagement.CompactionSegments = compactionSegmentsPolicy()
	reg, store := buildCompactionWiringRegistry(t, compactionWiringRegistryDeps(t, cfg, &fallbackBuilds, nil))

	req := spawnCompactionWiringChild(t, reg, store, subAgentTask(AgentTypeExplore, "inspect the codebase"), "explore-segments")
	requireCompactionSegmentsPolicy(t, "registry child", req.SegmentedCompaction)
}
