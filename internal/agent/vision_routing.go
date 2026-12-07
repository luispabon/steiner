package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tool"
)

// handleImagesForVision routes or strips pasted images for a model that
// cannot view images, mutating state in place. It acts on the latest
// generation's raw messages and leaves the summary prefix untouched. Returns
// mutated=true if any change was made to state.Conversation/state.Lineage.
//
// A user delivery carrying a pending image marker is fail-closed: its images
// must all reach either the model or the vision route. Any failure returns an
// error after discarding that message's tentative routed descriptions, and the
// caller quarantines the delivery instead of sending text without the images.
func (p *turnProgressor) handleImagesForVision(ctx context.Context, state *RunState) (bool, error) {
	// Image handling runs on the latest generation's raw messages only. The
	// summary prefix is carried untouched by the lineage, so folding
	// state.Conversation (prefix plus raw messages) into the generation's
	// messages would make FullMessages repeat the prefix.
	currentMessages := state.Lineage.SummaryPrefixStrippedMessages()
	if state.Lineage.Empty() {
		currentMessages = state.Conversation
	}
	turn := state.TurnCount + 1

	vc := p.request.VisionCapabilities
	if vc == nil {
		// Without a capability tracker the model's configured vision flag is the
		// only route decision. A model configured to drop images cannot deliver a
		// pending delivery at all.
		return false, p.handleImagesWithoutTracker(currentMessages, turn)
	}

	alias := p.request.ResolvedModel.Alias
	if vc.Get(alias) != VisionIncapable {
		return false, nil
	}

	if !p.visionRoutingDue(currentMessages) {
		return false, nil
	}
	p.notifyVisionDiscovery(vc, alias)

	newMessages := cloneMessages(currentMessages)
	originalMessages := cloneMessages(currentMessages)
	if err := p.routeVisionMessages(ctx, newMessages, originalMessages, vc.SubAgentConfigured(), turn); err != nil {
		return false, err
	}
	state.Lineage = state.Lineage.WithCurrentMessages(newMessages)
	state.Conversation = state.Lineage.FullMessages()

	return true, nil
}

// handleImagesWithoutTracker fails a pending image delivery that a model
// configured to drop images cannot route.
func (p *turnProgressor) handleImagesWithoutTracker(messages []Message, turn int) error {
	index := pendingImageDeliveryIndex(messages)
	if index < 0 || !hasImageData(messages[index]) {
		return nil
	}
	if p.modelDeclinesImages() {
		return p.imageDeliveryError(messages[index], turn, "the model is configured without image support and no vision route is available")
	}
	return nil
}

// visionRoutingDue reports whether this turn still needs its images routed or
// stripped.
func (p *turnProgressor) visionRoutingDue(messages []Message) bool {
	if !p.conversationHasPastedImages(messages) && !p.conversationHasDeferredReadImages(messages) {
		return false
	}
	// Leave the image in place so the model call fails closed instead of
	// stripping it and letting the child answer without the image.
	return !p.request.RequireImages
}

// notifyVisionDiscovery announces the routing decision once per model.
func (p *turnProgressor) notifyVisionDiscovery(vc *VisionCapabilities, alias string) {
	if !vc.TakeNotify(alias) {
		return
	}
	disposition := "routed"
	if !vc.SubAgentConfigured() {
		disposition = "stripped"
	}
	emitEvent(p.request.Events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
		Severity: "info",
		Kind:     "vision_discovery",
		Message:  fmt.Sprintf("model %s cannot view images; images will be %s", alias, disposition),
	}))
}

// routeVisionMessages routes or strips the images of every eligible message,
// reporting the first pending-delivery failure against its original message.
func (p *turnProgressor) routeVisionMessages(ctx context.Context, messages, original []Message, subAgentConfigured bool, turn int) error {
	for i := range messages {
		if !eligibleVisionMessage(messages[i]) {
			continue
		}
		if messages[i].PendingImageDelivery() != nil {
			if err := p.processPendingImageMessage(ctx, &messages[i], visionTaskContent(original, i), subAgentConfigured); err != nil {
				return p.imageDeliveryError(original[i], turn, err.Error())
			}
			continue
		}

		p.processImagesInMessage(ctx, &messages[i], subAgentConfigured, visionTaskContent(original, i))
	}
	return nil
}

// modelDeclinesImages reports whether the resolved model is known to drop
// image input, judging by the capability tracker when present and the
// configured vision flag otherwise.
func (p *turnProgressor) modelDeclinesImages() bool {
	if p.request.VisionCapabilities != nil {
		return p.request.VisionCapabilities.Get(p.request.ResolvedModel.Alias) == VisionIncapable
	}
	vision := p.request.ResolvedModel.Vision
	return vision != nil && !*vision
}

// pendingImageDeliveryIndex returns the index of the newest pending image
// delivery in messages, or -1 when there is none.
func pendingImageDeliveryIndex(messages []Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].PendingImageDelivery() != nil {
			return i
		}
	}
	return -1
}

// hasImageData reports whether msg still carries any image payload.
func hasImageData(msg Message) bool {
	for _, image := range msg.Images {
		if image.Data != "" {
			return true
		}
	}
	return false
}

// processPendingImageMessage routes every image of a pending delivery to the
// vision assistant. It is all-or-nothing: the first failure returns an error
// and the caller discards the message copy, so no partial descriptions reach
// the model.
func (p *turnProgressor) processPendingImageMessage(ctx context.Context, msg *Message, taskContent string, subAgentConfigured bool) error {
	if !subAgentConfigured {
		return errors.New("no vision sub-agent is configured")
	}
	for i := range msg.Images {
		if msg.Images[i].Data == "" {
			continue
		}
		if err := p.routeImageToVision(ctx, msg, &msg.Images[i], taskContent); err != nil {
			return err
		}
	}
	msg.Images = nil
	return nil
}

// imageDeliveryError builds the typed fail-closed error for a pending delivery.
func (p *turnProgressor) imageDeliveryError(msg Message, turn int, cause string) error {
	pending := msg.PendingImageDelivery()
	return &ImageDeliveryError{AttemptID: ImageDeliveryAttemptID(pending, turn), ImageIDs: ImageDeliveryImageIDs(pending), Cause: cause}
}

// conversationHasPastedImages scans for user-role messages with unstripped images.
func (p *turnProgressor) conversationHasPastedImages(msgs []Message) bool {
	for _, msg := range msgs {
		if msg.Role != MessageRoleUser {
			continue
		}
		for _, img := range msg.Images {
			if img.Data != "" {
				return true
			}
		}
	}
	return false
}

func (p *turnProgressor) conversationHasDeferredReadImages(msgs []Message) bool {
	for _, msg := range msgs {
		if isDeferredReadImageMessage(msg) {
			return true
		}
	}
	return false
}

func eligibleVisionMessage(msg Message) bool {
	return len(msg.Images) > 0 && (msg.Role == MessageRoleUser || (msg.Role == MessageRoleTool && msg.Name == "read"))
}

// processImagesInMessage processes (routes or strips) all images in a message.
// Captures the task content once to avoid subsequent images inheriting earlier
// images' appended descriptions in the vision task prompt.
func (p *turnProgressor) processImagesInMessage(ctx context.Context, msg *Message, subAgentConfigured bool, userText string) {
	originalContent := userText
	newImages := make([]ImageBlock, len(msg.Images))
	copy(newImages, msg.Images)

	for j := range newImages {
		if newImages[j].Data == "" {
			continue
		}

		if subAgentConfigured {
			if err := p.routeImageToVision(ctx, msg, &newImages[j], originalContent); err != nil {
				slog.Error("vision routing failed", "image_id", newImages[j].ID, "error", err)
				emitEvent(p.request.Events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
					Severity: "warn",
					Kind:     "vision_routing_failed",
					Message:  fmt.Sprintf("image %s routing failed: %s", newImages[j].ID, err),
				}))
				p.stripImageFallback(msg, &newImages[j])
			}
		} else {
			p.stripImageFallback(msg, &newImages[j])
		}
	}

	msg.Images = nil
}

// visionTaskContent returns the user request associated with a message. Read
// tool results contain image data but their content is tool output, so use the
// nearest preceding user message as the vision task context.
func visionTaskContent(messages []Message, index int) string {
	message := messages[index]
	if message.Role == MessageRoleTool && message.Name == "read" {
		if user, ok := latestUserMessage(messages[:index]); ok {
			return user.Content
		}
	}
	return message.Content
}

// VisionRoutingArgs returns the sub_agent tool arguments used when an image
// is automatically routed to a vision sub-agent. It is exported so
// internal/delegation can pin the argument shape against the real handler.
func VisionRoutingArgs(imageID, originalContent string) map[string]any {
	return map[string]any{
		"type":             "vision",
		"objective":        "Describe the attached image in full, exact detail so the main agent (which cannot see images) can rely entirely on your description.",
		"context":          fmt.Sprintf("The user's request to the main agent was: %s", strconv.Quote(originalContent)),
		"deliverable":      "A complete description covering layout, text (quoted verbatim), colours, dimensions, and anything notable, biased toward the user's request but comprehensive.",
		"constraints":      []string{},
		"success_criteria": []string{},
		"checks":           []string{},
		"image_id":         imageID,
	}
}

// routeImageToVision calls the vision tool for a single image and appends
// the result as an inline description block to the message's Content.
// originalContent is the relevant parent user request, or the message content
// when no parent user request is available.
func (p *turnProgressor) routeImageToVision(ctx context.Context, msg *Message, img *ImageBlock, originalContent string) error {
	if img.ID == "" {
		return errors.New("image has no ID")
	}

	args := VisionRoutingArgs(img.ID, originalContent)
	callID := fmt.Sprintf("vision-auto-%s", img.ID)

	emitEvent(p.request.Events, output.NewToolCallStartedEvent(0, "sub_agent", callID, args))

	ctx = tool.WithCallDiagnostics(ctx, tool.CallDiagnostics{Turn: 0, Model: p.request.ResolvedModel.BackendModelID})
	raw, err := p.request.Executor.Execute(ctx, "sub_agent", callID, args)
	if err != nil {
		return p.failVisionCall(callID, err)
	}

	env := normalizeToolResult(raw)
	if projected, ok := projectedToolResult(resultValue(raw)); ok {
		env.Content = projected
		env.Projected = true
	}
	if env.Content == "" {
		return p.failVisionCall(callID, errors.New("vision tool returned empty result"))
	}

	var result struct {
		Continuation *struct {
			AgentID string `json:"agent_id"`
		} `json:"continuation"`
		Status string `json:"status"`
		Reason string `json:"reason"`
		Output string `json:"output"`
	}
	if err := json.Unmarshal([]byte(env.Content), &result); err != nil {
		emitEvent(p.request.Events, output.NewToolCallFinishedEvent(0, "sub_agent", callID, "", err))
		return fmt.Errorf("unmarshal vision result: %w", err)
	}

	if result.Status == "failed" {
		reason := result.Reason
		if reason == "" {
			reason = "vision sub-agent failed"
		}
		return p.failVisionCall(callID, errors.New(reason))
	}

	if result.Output == "" {
		return p.failVisionCall(callID, errors.New("vision tool output is empty"))
	}

	description := fmt.Sprintf("[Image %s — you cannot view images directly. A vision assistant examined it and reports:\n%s",
		img.ID, result.Output)
	if result.Continuation != nil && result.Continuation.AgentID != "" {
		description += fmt.Sprintf("\nFor further detail about this image, call follow_up with agent_id \"%s\".", result.Continuation.AgentID)
	}
	description += "]"

	recordImageRewrite(msg)
	if msg.Content == "" {
		msg.Content = description
	} else {
		msg.Content = msg.Content + "\n" + description
	}

	img.Data = ""

	emitEvent(p.request.Events, output.NewToolCallFinishedEvent(0, "sub_agent", callID, env.Content, nil))

	emitEvent(p.request.Events, output.NewProviderDiagnosticEvent(output.ProviderDiagnosticEvent{
		Severity: "info",
		Kind:     "vision_routed",
		Message:  fmt.Sprintf("image %s routed to vision assistant: %s", img.ID, truncateForLog(result.Output, 200)),
	}))

	return nil
}

// failVisionCall emits a finished event for the failed vision call and
// returns the wrapped error.
func (p *turnProgressor) failVisionCall(callID string, err error) error {
	emitEvent(p.request.Events, output.NewToolCallFinishedEvent(0, "sub_agent", callID, "", err))
	return fmt.Errorf("vision call: %w", err)
}

// truncateForLog shortens s to at most max runes for a compact diagnostic
// line, appending an ellipsis marker when truncated.
func truncateForLog(s string, max int) string {
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

// stripImageFallback clears the image data and appends a minimal fallback note.
func (p *turnProgressor) stripImageFallback(msg *Message, img *ImageBlock) {
	fallback := "[Image could not be processed for a non-vision model]"
	recordImageRewrite(msg)
	if msg.Content == "" {
		msg.Content = fallback
	} else {
		msg.Content = msg.Content + "\n" + fallback
	}
	img.Data = ""
}

// recordImageRewrite records that image handling is about to rewrite a real user
// message's content, storing the user's own words first. The rewritten content
// carries routed descriptions or placeholder tokens instead of the request, and
// request selection never falls back to marked content, so the record is what
// keeps an image-and-text turn's text. Tool messages are tool output and are
// left unmarked.
func recordImageRewrite(msg *Message) {
	if !IsRealUserMessage(*msg) {
		return
	}
	if !msg.VisionRouted && msg.RequestText == "" {
		msg.RequestText = legacyRequestText(msg.Content)
	}
	msg.VisionRouted = true
}
