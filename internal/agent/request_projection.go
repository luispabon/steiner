package agent

import (
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
)

// toRequestProviderMessages is the replay-safe conversion for a provider
// request. A pending image delivery without the live attempt's permit fails
// closed. With segmented compaction enabled it additionally marks the last
// immutable summary segment, so the wire can place a cache breakpoint on the
// prefix that no longer changes. Estimation, diagnostics and snapshot callers
// stay on ToReplaySafeProviderMessages and never see the marker. With the flag
// off the projection is byte-identical to that unmarked conversion, even for a
// conversation that still carries segment metadata.
func toRequestProviderMessages(messages []Message, segmentedCompaction bool) ([]provider.Message, error) {
	replay := ReplaySafeConversation(messages)
	out, err := toProviderMessagesChecked(replay)
	if err != nil {
		return nil, err
	}
	if !segmentedCompaction {
		return out, nil
	}
	segments, _, status := scanSegmentChainShape(replay)
	// Only a validated chain earns the boundary: a legacy or malformed chain
	// leaves the request unmarked.
	if status != chainValid {
		return out, nil
	}
	out[segments-1].CacheBoundary = true
	return out, nil
}

// requestAssemblyOptions builds prompt assembly options for a provider request,
// so the projection marks the immutable segment boundary when segmented
// compaction is enabled for that request. A conversation holding a pending
// delivery without a live permit returns an error instead of projecting it.
func requestAssemblyOptions(base prompt.AssemblyOptions, state RunState, segmentedCompaction bool) (prompt.AssemblyOptions, error) {
	conversation, err := toRequestProviderMessages(conversationForProjection(state), segmentedCompaction)
	if err != nil {
		return prompt.AssemblyOptions{}, err
	}
	base.Conversation = conversation
	return base, nil
}
