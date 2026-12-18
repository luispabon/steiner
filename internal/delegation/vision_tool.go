package delegation

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool"
)

// newVisionHandler returns a handler for the vision agent type.
// It reads the image from the ImageStore, base64-encodes it, injects it into the
// Spec, and spawns a child agent. The result includes the agent_id so
// the caller can use follow_up for additional questions about the same image.
func newVisionHandler(deps SpecializedToolDeps) func(ctx context.Context, input map[string]any) (any, error) {
	ensureSupervisor(&deps.SubAgentHandlerDeps)
	return func(ctx context.Context, input map[string]any) (any, error) {
		if err := requireGroupScope(deps.SubAgentHandlerDeps, input); err != nil {
			return nil, err
		}
		brief, err := parseStructuredBrief(string(AgentTypeVision), input)
		if err != nil {
			return nil, tool.WithModelGuidance(err)
		}

		worktreeFrom, err := parseWorktreeFrom(string(AgentTypeVision), input)
		if err != nil {
			return nil, err
		}
		if worktreeFrom != "" && !acceptsWorktreeFrom(AgentTypeVision) {
			return nil, worktreeFromTypeError(string(AgentTypeVision), AgentTypeVision)
		}

		task := assembleTaskContent(brief)

		imageID, _ := input["image_id"].(string)
		if imageID == "" {
			return nil, tool.WithModelGuidance(errors.New("vision: image_id is required"))
		}

		imgBlock, err := loadVisionImageBlock(imageID, deps.ImageStore)
		if err != nil {
			return nil, err
		}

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
			AgentType:    AgentTypeVision,
			SystemPrompt: AgentSystemPrompt(AgentTypeVision),
			ParentCallID: callID,
			BatchID:      agent.ToolBatchIDFrom(ctx),
			AgentID:      agentID,
			Images:       []provider.ImageBlock{imgBlock},
		}

		allowedTools, resolvedProvider, resolvedModel, err := resolveToolsAndModel(AgentTypeVision, agentID, deps)
		if err != nil {
			emitDelegateFailed(deps.Events, spec, AgentTypeVision, err.Error())
			return nil, childSetupError(err)
		}
		if agent.VisionStateFromPtr(resolvedModel.Vision) == agent.VisionIncapable {
			err := tool.WithModelGuidance(fmt.Errorf("vision: model %q cannot view images; set sub_agents.vision to a vision-capable model or change the profile default_model", resolvedModel.Alias))
			emitDelegateFailed(deps.Events, spec, AgentTypeVision, err.Error())
			return nil, err
		}

		// A rejected context_from reference returns before the plan or child is
		// created, so nothing is dispatched.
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

		plan := &delegatePlan{modelAlias: resolvedModel.Alias, group: groupInput(input)}
		plan.provision = func(childCtx context.Context, plan *delegatePlan) error {
			req, limits, err := BuildChildRun(childCtx, deps.SubAgentHandlerDeps, ChildBootstrapOverrides{
				AgentType:     AgentTypeVision,
				AllowedTools:  allowedTools,
				Provider:      resolvedProvider,
				ResolvedModel: resolvedModel,
				ProjectRoot:   deps.WorkDir,
			}, spec)
			if err != nil {
				return fmt.Errorf("vision: build child run: %w", err)
			}
			plan.req = req
			plan.limits = limits
			plan.modelAlias = req.ResolvedModel.Alias
			spec.Limits = limits
			return nil
		}
		result, err := runRegisteredDelegate(ctx, deps, spec, plan, "vision", func(result tool.ExecutionResult) tool.ExecutionResult {
			return result
		})
		if err != nil {
			return nil, err
		}
		return result, nil
	}
}

// loadVisionImageBlock reads the image identified by imageID from the store,
// base64-encodes it, and returns a provider.ImageBlock ready for sub-agent injection.
func loadVisionImageBlock(imageID string, store *agent.ImageStore) (provider.ImageBlock, error) {
	if store == nil {
		return provider.ImageBlock{}, errors.New("vision: ImageStore is not configured")
	}
	ref, ok := store.Get(imageID)
	if !ok {
		return provider.ImageBlock{}, fmt.Errorf("vision: image %q is not registered in this conversation", imageID)
	}
	if ref.FilePath == "" {
		return provider.ImageBlock{}, fmt.Errorf("vision: image %q is no longer available; paste it again", imageID)
	}
	data, err := os.ReadFile(ref.FilePath)
	if err != nil {
		return provider.ImageBlock{}, fmt.Errorf("vision: image %q is no longer available (it may have been pruned); paste it again: %w", imageID, err)
	}
	return provider.ImageBlock{
		MediaType: ref.MediaType,
		Data:      base64.StdEncoding.EncodeToString(data),
		Width:     ref.Width,
		Height:    ref.Height,
		SizeBytes: ref.SizeBytes,
	}, nil
}
