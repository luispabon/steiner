package delegation

import (
	"context"
	"time"

	"github.com/luispabon/steiner/internal/evt"
)

// applyDispatchGate coordinates same-cache-key sibling delegations so concurrent
// same-AgentType children do not race each other over a provider cache that is only
// warm once a leader has populated it. It returns an events sink and release function.
func applyDispatchGate(ctx context.Context, store *CacheKeyStore, cacheKey string, occ evt.DelegationOccurrence, parentEvents, childEvents evt.EventSink) (evt.EventSink, func()) {
	if store == nil {
		return childEvents, func() {}
	}
	isLeader, release, wait := store.beginDispatch(cacheKey)
	if isLeader {
		firstResponse := func() { release(evt.DelegationCacheReleaseLeaderFirstResponse) }
		return newDispatchReleaseSink(childEvents, firstResponse), func() { release(evt.DelegationCacheReleaseLeaderExited) }
	}
	start := time.Now()
	if parentEvents != nil {
		parentEvents.Emit(evt.NewDelegationCacheWaitingEvent(occ, start.Add(dispatchGateTimeout)))
	}
	reason := wait(ctx)
	if parentEvents != nil {
		parentEvents.Emit(evt.NewDelegationCacheReleasedEvent(occ, reason, time.Since(start).Milliseconds()))
	}
	return childEvents, func() {}
}
