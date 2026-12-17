package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/usagestats"
)

var requestIDSeq atomic.Uint64

func newRequestID() string { return fmt.Sprintf("req-%d", requestIDSeq.Add(1)) }

// UsageTokenCounts returns usage's cache token accounting: the non-cached prompt
// input, cache read tokens, cache create tokens, and the prompt-side input total
// the provider reported cache data for. A nil usage returns zero counts.
//
// It lives in agent rather than provider or usagestats because both the agent
// and the advisor consume it (advisor already imports agent). Moving it to
// usagestats would add a runtime usagestats import of provider, which today is
// only a test-only edge in the usagestats tests.
func UsageTokenCounts(usage *provider.UsageStats) (input, read, create, reported int) {
	if usage == nil {
		return 0, 0, 0, 0
	}
	input = usage.NonCachedPromptTokens()
	read = usage.CacheReadInputTokens
	create = usage.CacheCreationInputTokens
	reported, _ = usagestats.CacheReportedInput(usage.PromptTokens, read, create, usage.CacheReported)
	return input, read, create, reported
}

var errRetryTurnForVision = errors.New("retry turn for vision capability change")

// ErrImagesRequired reports that a model call had to send an image but the
// resolved model would drop it, either because it is known vision-incapable or
// because the provider rejected the image.
var ErrImagesRequired = errors.New("image input is required but the model would drop it; set sub_agents.vision to a vision-capable model or change the profile default_model")

type chatExecOptions struct {
	prefit *prompt.RequestTokenBudget
	// onSend, when non-nil, observes each provider delivery attempt with the
	// request actually handed to it and whether that attempt streams. Cache
	// diagnostics use it to fingerprint the real wire payload.
	onSend func(provider.ChatRequest, bool)
}

// observeSend reports one delivery attempt to the options hook when one is
// configured. It is a no-op otherwise.
func (o chatExecOptions) observeSend(req provider.ChatRequest, stream bool) {
	if o.onSend != nil {
		o.onSend(req, stream)
	}
}

func recordModelUsage(req RunRequest, usage *provider.UsageStats, kind usagestats.CallKind) {
	if req.UsageRecorder == nil || usage == nil {
		return
	}
	req.UsageRecorder.Record(usagestats.Observation{
		ProviderAlias:          req.ResolvedModel.ProviderAlias,
		ProviderType:           string(req.ResolvedModel.EffectiveProviderType),
		ConfiguredProviderType: string(req.ResolvedModel.ProviderConfig.Type),
		BackendModelID:         req.ResolvedModel.BackendModelID,
		PromptTokens:           usage.PromptTokens, CompletionTokens: usage.CompletionTokens,
		CacheReadTokens: usage.CacheReadInputTokens, CacheCreateTokens: usage.CacheCreationInputTokens,
		ReasoningTokens: usage.ReasoningTokens, CacheReported: usage.CacheReported,
		ReportedCostUSD: provider.RecordedCostUSD(usage, req.ResolvedModel.EffectiveProviderType),
		Source:          req.UsageSource, CallKind: kind,
	})
}

func shouldStripImages(vision *bool, modelAlias string, capabilities *VisionCapabilities) bool {
	if capabilities != nil {
		return capabilities.Get(modelAlias) == VisionIncapable
	}
	return vision != nil && !*vision
}

func stripImagesIfVisionDisabled(vision *bool, messages []provider.Message, modelAlias string, turn int, events output.EventSink, capabilities *VisionCapabilities) ([]provider.Message, bool) {
	if !shouldStripImages(vision, modelAlias, capabilities) || !requestHasImages(messages) {
		return messages, false
	}
	stripped := provider.CloneMessages(messages)
	for i := range stripped {
		if len(stripped[i].Images) == 0 {
			// Nothing was stripped from this message, so it is left untouched.
			continue
		}
		stripped[i].Images = nil
	}
	emitEvent(events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
		Turn: turn, Severity: "warning", Kind: "vision_disabled",
		Message: fmt.Sprintf("model %s does not support vision; image attachments stripped from request", modelAlias),
	}))
	return stripped, true
}

func newAPIRequestEvent(model string, messages []provider.Message, tools []provider.ToolSpec, maxTokens *int, blocks []prompt.ContextBlock, budget prompt.ModelTokenBudget, estimatedPromptTokens, rawPromptTokens int, isCompaction bool) output.Event {
	event := output.NewAPIRequestEvent(model, messages, tools, maxTokens, blocks, budget, estimatedPromptTokens, rawPromptTokens)
	if isCompaction {
		event = output.WithAPIRequestKind(event, output.APIRequestKindCompaction)
	}
	return event
}

func fitChatRequest(ctx context.Context, req provider.ChatRequest, budget prompt.ModelTokenBudget, isCompaction bool, opts chatExecOptions) (prompt.RequestTokenBudget, int, int, error) {
	if opts.prefit != nil && !isCompaction {
		if err := ctx.Err(); err != nil {
			return prompt.RequestTokenBudget{}, 0, 0, err
		}
		fit := *opts.prefit
		return fit, fit.EstimatedPromptTokens, fit.RawEstimatedPromptTokens, nil
	}
	if budget.ContextSize > 0 {
		var fit prompt.RequestTokenBudget
		var err error
		if isCompaction {
			fit, err = budget.FitCompactionRequest(ctx, req)
		} else {
			fit, err = budget.FitRequest(ctx, req)
		}
		if err != nil {
			return prompt.RequestTokenBudget{}, 0, 0, err
		}
		return fit, fit.EstimatedPromptTokens, fit.RawEstimatedPromptTokens, nil
	}
	estimate, err := provider.EstimateChatRequestTokenEstimate(ctx, req)
	if err != nil {
		// Fallback: without a context window there is no fit check, so an
		// estimator failure is not fatal here. The request still goes out and
		// the reported token counts stay zero.
		return prompt.RequestTokenBudget{}, 0, 0, nil
	}
	return prompt.RequestTokenBudget{}, estimate.Tokens, estimate.RawTokens, nil
}

func executeChatRequestWithOptions(ctx context.Context, prov provider.Provider, turn int, req provider.ChatRequest, budget prompt.ModelTokenBudget, events output.EventSink, blocks []prompt.ContextBlock, isCompaction bool, streamingPreferred bool, skipNonStream *bool, opts chatExecOptions, onIssue func([]provider.Message)) (provider.ChatResponse, time.Time, error) {
	fit, estimatedPromptTokens, rawPromptTokens, err := fitChatRequest(ctx, req, budget, isCompaction, opts)
	if err != nil {
		return provider.ChatResponse{}, time.Time{}, err
	}
	if opts.prefit != nil || budget.ContextSize > 0 {
		if !fit.Fits {
			if isCompaction {
				return provider.ChatResponse{}, time.Time{}, fmt.Errorf("compaction request exceeds context window: %s", fit.String())
			}
			return provider.ChatResponse{}, time.Time{}, fmt.Errorf("request exceeds context window: %s", fit.String())
		}
	}
	req.RawPromptTokenEstimate = rawPromptTokens
	if onIssue != nil {
		onIssue(req.Messages)
	}
	requestID := newRequestID()
	emitEvent(events, output.WithAPICallIdentity(newAPIRequestEvent(req.Model, req.Messages, req.Tools, req.MaxTokens, blocks, budget, estimatedPromptTokens, rawPromptTokens, isCompaction), turn, requestID))
	if !streamingPreferred && (skipNonStream == nil || !*skipNonStream) {
		opts.observeSend(req, false)
		response, done, err := tryNonStreamFirst(ctx, prov, turn, req, requestID, events, skipNonStream)
		if done {
			return response, time.Time{}, err
		}
	}
	opts.observeSend(req, true)
	stream, err := prov.StreamChatCompletion(ctx, req)
	if err == nil {
		var firstChunkTime time.Time
		response, streamErr := consumeModelStream(ctx, events, turn, stream, output.ChunkSourceAssistant, &firstChunkTime)
		if streamErr != nil {
			emitEvent(events, output.WithAPICallIdentity(output.NewAPIResponseEvent(nil, nil, "", streamErr), turn, requestID))
			return response, firstChunkTime, streamErr
		}
		emitEvent(events, output.WithAPICallIdentity(output.NewAPIResponseEvent(response.Message, response.Usage, response.FinishReason, nil), turn, requestID))
		return response, firstChunkTime, nil
	}
	if _, ok := provider.AsUsageLimit(err); ok {
		emitEvent(events, output.WithAPICallIdentity(output.NewAPIResponseEvent(nil, nil, "", err), turn, requestID))
		return provider.ChatResponse{}, time.Time{}, err
	}
	opts.observeSend(req, false)
	response, chatErr := prov.ChatCompletion(ctx, req)
	emitEvent(events, output.WithAPICallIdentity(output.NewAPIResponseEvent(response.Message, response.Usage, response.FinishReason, chatErr), turn, requestID))
	if chatErr != nil {
		return provider.ChatResponse{}, time.Time{}, chatErr
	}
	emitResponseWarnings(events, turn, response)
	return response, time.Time{}, nil
}

// emitResponseWarnings reports the diagnostic warnings a non-streaming call
// could not deliver as chunks. A streaming caller reads them from
// ChatChunk.Diagnostic instead.
func emitResponseWarnings(events output.EventSink, turn int, response provider.ChatResponse) {
	for _, warning := range response.Warnings {
		emitEvent(events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{Turn: turn, Severity: "warning", Message: warning}))
	}
}

func tryNonStreamFirst(ctx context.Context, prov provider.Provider, turn int, req provider.ChatRequest, requestID string, events output.EventSink, skipNonStream *bool) (provider.ChatResponse, bool, error) {
	response, chatErr := prov.ChatCompletion(ctx, req)
	if chatErr == nil {
		emitEvent(events, output.WithAPICallIdentity(output.NewAPIResponseEvent(response.Message, response.Usage, response.FinishReason, nil), turn, requestID))
		emitResponseWarnings(events, turn, response)
		return response, true, nil
	}
	if _, ok := provider.AsUsageLimit(chatErr); ok {
		emitEvent(events, output.WithAPICallIdentity(output.NewAPIResponseEvent(nil, nil, "", chatErr), turn, requestID))
		return provider.ChatResponse{}, true, chatErr
	}
	if IsStreamRequiredError(chatErr) {
		if skipNonStream != nil {
			*skipNonStream = true
		}
		emitEvent(events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{Turn: turn, Severity: "warning", Kind: "stream_required", Message: fmt.Sprintf("model requires streaming; non-stream requests will be skipped in subsequent turns: %v", chatErr)}))
	}
	if provider.IsStatefulTranscript(prov) {
		emitEvent(events, output.WithAPICallIdentity(output.NewAPIResponseEvent(nil, nil, "", chatErr), turn, requestID))
		return provider.ChatResponse{}, true, chatErr
	}
	return provider.ChatResponse{}, false, nil
}

// IsStreamRequiredError reports whether err is the provider's stream-required rejection.
func IsStreamRequiredError(err error) bool {
	if err == nil {
		return false
	}
	var httpErr *provider.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != 400 {
		return false
	}
	body := strings.ToLower(httpErr.Body)
	return strings.Contains(body, "stream") && (strings.Contains(body, "must") || strings.Contains(body, "required"))
}

//nolint:unparam // The compatibility wrapper keeps direct callers prefit-free.
func completeModelCall(ctx context.Context, req RunRequest, turn int, chatRequest provider.ChatRequest, blocks []prompt.ContextBlock, budget prompt.ModelTokenBudget, skipNonStream *bool) (provider.ChatResponse, time.Time, error) {
	return completeModelCallWithOptions(ctx, req, turn, chatRequest, blocks, budget, skipNonStream, chatExecOptions{})
}

// requireImagesRejection returns a fail-closed error when a run that requires
// images receives a 400 image rejection. It latches the child run's own
// capability tracker incapable, so later calls in that child fail fast; the
// parent session tracker is unchanged. Nil means normal retry behavior applies.
func requireImagesRejection(req RunRequest, err error) error {
	if !req.RequireImages {
		return nil
	}
	if req.VisionCapabilities != nil {
		req.VisionCapabilities.LatchIncapable(req.ResolvedModel.Alias)
	}
	return fmt.Errorf("model %s rejected image attachments: %w: %w", req.ResolvedModel.Alias, err, ErrImagesRequired)
}

func completeModelCallWithOptions(ctx context.Context, req RunRequest, turn int, chatRequest provider.ChatRequest, blocks []prompt.ContextBlock, budget prompt.ModelTokenBudget, skipNonStream *bool, opts chatExecOptions) (provider.ChatResponse, time.Time, error) {
	if err := requiredImagesError(req, chatRequest.Messages); err != nil {
		return provider.ChatResponse{}, time.Time{}, err
	}
	var imagesStripped bool
	chatRequest.Messages, imagesStripped = stripImagesIfVisionDisabled(req.ResolvedModel.Vision, chatRequest.Messages, req.ResolvedModel.Alias, turn, req.Events, req.VisionCapabilities)
	if imagesStripped {
		opts.prefit = nil
	}
	var stats requestCacheStats
	onIssue := func(messages []provider.Message) { stats = computeRequestCacheStats(req, messages) }
	sendHook := wireCacheSendHook(ctx, req, &stats)
	opts.onSend = sendHook
	response, firstChunkTime, err := executeChatRequestWithOptions(ctx, req.Provider, turn, chatRequest, budget, req.Events, blocks, false, req.StreamingPreferred, skipNonStream, opts, onIssue)
	if err == nil {
		recordSuccessfulCall(req, response, turn, stats)
		return response, firstChunkTime, nil
	}
	if !shouldRetryWithoutImages(err, chatRequest.Messages) {
		return response, firstChunkTime, err
	}
	if requiredErr := requireImagesRejection(req, err); requiredErr != nil {
		return provider.ChatResponse{}, time.Time{}, requiredErr
	}
	if latchVisionIncapable(req, turn) {
		return provider.ChatResponse{}, time.Time{}, errRetryTurnForVision
	}
	if req.imageDeliveryRequired {
		// A user image delivery must not degrade to a text-only retry.
		return provider.ChatResponse{}, time.Time{}, fmt.Errorf("model %s rejected required image attachments: %w: %w", req.ResolvedModel.Alias, err, ErrImagesRequired)
	}
	emitEvent(req.Events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{Turn: turn, Severity: "warning", Kind: "vision_fallback", Message: fmt.Sprintf("model %s rejected image attachments with HTTP 400; retrying once without images", req.ResolvedModel.Alias)}))
	chatRequest.Messages = imagesWithoutData(chatRequest.Messages)
	retryResp, retryFirst, retryErr := executeChatRequestWithOptions(ctx, req.Provider, turn, chatRequest, budget, req.Events, blocks, false, req.StreamingPreferred, skipNonStream, chatExecOptions{onSend: sendHook}, onIssue)
	if retryErr == nil {
		recordSuccessfulCall(req, retryResp, turn, stats)
	}
	return retryResp, retryFirst, retryErr
}

// requiredImagesError fails a run that requires images before it sends a model
// that would drop them.
func requiredImagesError(req RunRequest, messages []provider.Message) error {
	if !req.RequireImages || !requestHasImages(messages) || !shouldStripImages(req.ResolvedModel.Vision, req.ResolvedModel.Alias, req.VisionCapabilities) {
		return nil
	}
	return fmt.Errorf("model %s cannot view images: %w", req.ResolvedModel.Alias, ErrImagesRequired)
}

// latchVisionIncapable records an image rejection against the model and reports
// whether the turn should retry with the new capability.
func latchVisionIncapable(req RunRequest, turn int) bool {
	if req.VisionCapabilities == nil || req.VisionCapabilities.Get(req.ResolvedModel.Alias) == VisionIncapable {
		return false
	}
	if !req.VisionCapabilities.LatchIncapable(req.ResolvedModel.Alias) {
		return false
	}
	if req.VisionCapabilities.TakeNotify(req.ResolvedModel.Alias) {
		disposition := "routed"
		if !req.VisionCapabilities.SubAgentConfigured() {
			disposition = "stripped"
		}
		emitEvent(req.Events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{Turn: turn, Severity: "info", Kind: "vision_discovery", Message: fmt.Sprintf("model %s cannot view images; images will be %s", req.ResolvedModel.Alias, disposition)}))
	}
	return true
}

// recordSuccessfulCall records usage and cache diagnostics for a call that
// reached the provider.
func recordSuccessfulCall(req RunRequest, response provider.ChatResponse, turn int, stats requestCacheStats) {
	recordModelUsage(req, response.Usage, usagestats.CallKindNormal)
	emitCacheDiagnostic(req, response, "", turn, stats)
	promoteRequestCacheStats(req, stats)
}

// imagesWithoutData clones messages without their image payloads for a
// text-only retry.
func imagesWithoutData(messages []provider.Message) []provider.Message {
	stripped := provider.CloneMessages(messages)
	for i := range stripped {
		stripped[i].Images = nil
	}
	return stripped
}

func tokenCount(usage *provider.UsageStats) int {
	if count := provider.UsageCompletionTokenCount(usage); count > 0 {
		return count
	}
	return 0
}
