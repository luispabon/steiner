package provider

// anthropicAdvisorCacheTTL is the extended ephemeral cache TTL used for
// advisor-shaped requests, in place of the provider's default 5m window.
const anthropicAdvisorCacheTTL = "1h"

// anthropicAdvisorBreakpointSpacing is the number of content blocks between
// intermediate cache breakpoints placed in the reusable conversation tail of
// an advisor-shaped request. It must stay at or below the provider's 20-block
// backward lookback so a later request's breakpoint can still find an
// earlier one's cached entry.
const anthropicAdvisorBreakpointSpacing = 15

// anthropicMaxCacheBreakpoints is the maximum number of cache_control
// breakpoints allowed per request by the Anthropic API.
const anthropicMaxCacheBreakpoints = 4

func markStaticPrefixBreakpoint(wire *anthropicRequest, cc *anthropicCacheControl) int {
	if len(wire.System) > 0 {
		wire.System[len(wire.System)-1].CacheControl = cc
		return 1
	}
	if len(wire.Tools) > 0 {
		wire.Tools[len(wire.Tools)-1].CacheControl = cc
		return 1
	}
	return 0
}

func assignCacheBreakpoints(wire *anthropicRequest) {
	cacheControl := &anthropicCacheControl{Type: "ephemeral"}
	numBreakpoints := markStaticPrefixBreakpoint(wire, cacheControl)

	// ROLLING CONVERSATION: mark the final block and the second-to-last user
	// message's last block. Image data is stripped after one request, so a
	// breakpoint at or after the first volatile block would write a cache entry
	// that is never read back; the rolling breakpoint moves to just before it.
	if len(wire.Messages) == 0 {
		return
	}

	volatile := firstVolatileBlock(wire.Messages)

	finalMsg, finalBlock := rollingBreakpointTarget(wire.Messages, volatile)
	if finalMsg >= 0 && finalBlock >= 0 && numBreakpoints < anthropicMaxCacheBreakpoints {
		wire.Messages[finalMsg].Content[finalBlock].CacheControl = cacheControl
		numBreakpoints++
	}

	userMsgIndices := lastNUserMsgIndices(wire.Messages, 2)
	if len(userMsgIndices) >= 2 && numBreakpoints < anthropicMaxCacheBreakpoints {
		userMsg := userMsgIndices[0]
		userBlock := len(wire.Messages[userMsg].Content) - 1
		candidate := anthropicBlockRef{msg: userMsg, block: userBlock}
		if userBlock >= 0 && blockBefore(candidate, volatile) && (userMsg != finalMsg || userBlock != finalBlock) {
			wire.Messages[userMsg].Content[userBlock].CacheControl = cacheControl
			numBreakpoints++
		}
	}

	// SEGMENT BOUNDARY: the remaining slot goes on the block that ends the
	// immutable segment prefix, tracked during wire construction. It never
	// displaces a rolling breakpoint.
	if wire.segmentBoundary != nil {
		markSegmentBoundaryBreakpoint(wire, wire.segmentBoundary, volatile, numBreakpoints, cacheControl)
	}
}

// rollingBreakpointTarget returns the block for the rolling breakpoint (-1
// when none), given the first volatile block (nil when nothing is volatile).
func rollingBreakpointTarget(messages []anthropicMessage, volatile *anthropicBlockRef) (msg, block int) {
	msg = len(messages) - 1
	block = len(messages[msg].Content) - 1
	if volatile == nil {
		return msg, block
	}
	msg, block = volatile.msg, volatile.block-1
	if block < 0 {
		msg--
		if msg >= 0 {
			block = len(messages[msg].Content) - 1
		}
	}
	return msg, block
}

// firstVolatileBlock returns the position of the first block marked volatile,
// or nil when no block is volatile.
func firstVolatileBlock(messages []anthropicMessage) *anthropicBlockRef {
	for i, msg := range messages {
		for j, block := range msg.Content {
			if block.volatile {
				return &anthropicBlockRef{msg: i, block: j}
			}
		}
	}
	return nil
}

// blockBefore reports whether ref precedes the first volatile block; a nil
// limit means no block is volatile, so every position qualifies.
func blockBefore(ref anthropicBlockRef, limit *anthropicBlockRef) bool {
	if limit == nil {
		return true
	}
	return ref.msg < limit.msg || (ref.msg == limit.msg && ref.block < limit.block)
}

// assignAdvisorCacheBreakpoints places cache breakpoints for advisor-shaped
// requests: the last system block, then breakpoints spaced every
// anthropicAdvisorBreakpointSpacing content blocks walking backward from the
// end of the reusable conversation tail (i.e. excluding the final message,
// which is the per-call unique suffix and can never be read back). All
// breakpoints carry the extended anthropicAdvisorCacheTTL.
func assignAdvisorCacheBreakpoints(wire *anthropicRequest) {
	cacheControl := &anthropicCacheControl{Type: "ephemeral", TTL: anthropicAdvisorCacheTTL}
	numBreakpoints := markStaticPrefixBreakpoint(wire, cacheControl)

	// Exclude the final message (the unique per-call suffix) from the
	// reusable tail eligible for breakpoints.
	if len(wire.Messages) <= 1 {
		return
	}
	tail := wire.Messages[:len(wire.Messages)-1]

	// distanceFromEnd counts content blocks walking backward from the last
	// block of the tail (distance 0). Breakpoints land at distance 0, 15,
	// 30, 45, ... until the anthropicMaxCacheBreakpoints budget is spent.
	distanceFromEnd := 0
	for i := len(tail) - 1; i >= 0 && numBreakpoints < anthropicMaxCacheBreakpoints; i-- {
		for j := len(tail[i].Content) - 1; j >= 0 && numBreakpoints < anthropicMaxCacheBreakpoints; j-- {
			if distanceFromEnd%anthropicAdvisorBreakpointSpacing == 0 {
				tail[i].Content[j].CacheControl = cacheControl
				numBreakpoints++
			}
			distanceFromEnd++
		}
	}
}

func lastNUserMsgIndices(messages []anthropicMessage, n int) []int {
	if n <= 0 || len(messages) == 0 {
		return nil
	}
	indices := make([]int, 0, n)
	for i := len(messages) - 1; i >= 0 && len(indices) < n; i-- {
		if messages[i].Role != "user" {
			continue
		}
		indices = append(indices, i)
	}
	for left, right := 0, len(indices)-1; left < right; left, right = left+1, right-1 {
		indices[left], indices[right] = indices[right], indices[left]
	}
	return indices
}
