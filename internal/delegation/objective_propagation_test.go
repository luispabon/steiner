package delegation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/tool"
)

// TestSpecObjectiveIsNotWireField pins Objective as internal bookkeeping: it
// must not change the child request or persisted-spec wire format.
func TestSpecObjectiveIsNotWireField(t *testing.T) {
	data, err := json.Marshal(Spec{Task: "task", AgentID: "child-1", Objective: "raw objective"})
	if err != nil {
		t.Fatalf("marshal spec: %v", err)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(data, &keys); err != nil {
		t.Fatalf("unmarshal spec: %v", err)
	}
	if _, ok := keys["objective"]; ok {
		t.Errorf("spec wire format carries objective: %s", data)
	}
}

// TestObjectiveReachesChildJob verifies the raw brief objective survives from
// the handler's brief through Spec into ChildJob for specialized and vision
// delegates, while the task content used for the child prompt is unchanged.
func TestObjectiveReachesChildJob(t *testing.T) {
	const objective = "Trace every retry call site in the loader"
	for _, tc := range []struct {
		name      string
		agentType AgentType
		withImage bool
	}{
		{name: "specialized", agentType: AgentTypeExplore},
		{name: "vision", agentType: AgentTypeVision, withImage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gate := make(chan struct{})
			deps := minimalDeps(&mockRunner{runFunc: func(context.Context, agent.RunRequest) (agent.RunState, error) {
				<-gate
				return successRunState(), nil
			}})
			deps.AsyncSubAgents = true
			sup, _ := newAsyncSupervisor(1)
			deps.Supervisor = sup
			deps.GroupScope = openTestScope(t, sup)

			// Hold the only running slot so the delegate under test stays queued
			// and inspectable instead of completing and being pruned.
			blockerStarted, blockerRelease := make(chan struct{}), make(chan struct{})
			if _, _, err := sup.Spawn(context.Background(), ChildJob{AgentID: "blocker", Execute: func(context.Context) (tool.ExecutionResult, error) {
				close(blockerStarted)
				<-blockerRelease
				return tool.ExecutionResult{}, nil
			}}); err != nil {
				t.Fatalf("spawn blocker: %v", err)
			}
			<-blockerStarted

			input := subAgentTask(tc.agentType, objective)
			if tc.withImage {
				root := t.TempDir()
				imagePath := filepath.Join(root, "image.png")
				if err := os.WriteFile(imagePath, []byte("image"), 0o600); err != nil {
					t.Fatalf("write image: %v", err)
				}
				deps.ImageStore = agent.NewImageStore(root)
				input["image_id"] = deps.ImageStore.Register(imagePath, "image/png", 1, 1, 5).ID
			}

			handler := newSpecializedHandler(tc.agentType, deps)
			if tc.withImage {
				handler = newVisionHandler(deps)
			}
			got, err := handler(context.Background(), input)
			if err != nil {
				t.Fatalf("handler error: %v", err)
			}
			result, ok := got.(tool.ExecutionResult)
			if !ok {
				t.Fatalf("handler result = %T, want tool.ExecutionResult", got)
			}
			ack, ok := result.Value.(AckResult)
			if !ok {
				t.Fatalf("result value = %T, want AckResult", result.Value)
			}
			if !ack.Queued {
				t.Fatalf("ack = %+v, want queued behind the blocker", ack)
			}

			sup.mu.Lock()
			state := sup.jobs[ack.AgentID]
			var job ChildJob
			if state != nil {
				job = state.job
			}
			sup.mu.Unlock()
			if state == nil {
				t.Fatalf("no queued job for agent %q", ack.AgentID)
			}
			if job.Objective != objective {
				t.Errorf("ChildJob.Objective = %q, want %q", job.Objective, objective)
			}

			brief, err := parseStructuredBrief(string(tc.agentType), input)
			if err != nil {
				t.Fatalf("parse brief: %v", err)
			}
			if want := truncateTaskPreview(assembleTaskContent(brief), 120); job.ObjectivePreview != want {
				t.Errorf("ChildJob.ObjectivePreview = %q, want %q", job.ObjectivePreview, want)
			}

			close(gate)
			close(blockerRelease)
			sup.Shutdown(context.Background(), CancelCauseSystem)
		})
	}
}
