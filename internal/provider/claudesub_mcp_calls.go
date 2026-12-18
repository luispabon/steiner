package provider

import "log/slog"

// beginCall allocates the per-call state for a tool-use id. steiner calls it as
// soon as the CLI emits a tool_use block, before the matching tools/call may
// arrive, and holds the returned call to resolve the result later, so resolve
// works whether it runs before or after the tools/call (D18). Registration is
// the only way to obtain a resolvable call, so a result is never stored for an
// id that was not explicitly opened, and a reused id gets a fresh call rather
// than the retired one.
func (h *claudeSubMCPHost) beginCall(id string) *claudeSubCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	if call, ok := h.calls[id]; ok {
		call.registered = true
		return call
	}
	h.forgetRetiredLocked(id)
	call := &claudeSubCall{id: id, registered: true}
	h.calls[id] = call
	return call
}

// claudeSubOpenResult is the outcome of a tools/call trying to own a call. On
// claudeSubCallAcquired the handler owns call at generation gen and blocks on
// waiter when non-nil, or claims the stored result when nil. On
// claudeSubCallReplay, replay holds the kept result of an already claimed id.
type claudeSubOpenResult struct {
	state         claudeSubCallState
	call          *claudeSubCall
	waiter        chan struct{}
	gen           uint64
	replay        *claudeSubToolResult
	recoveredKind string
}

// openCall gives this tools/call handler ownership of the call for id, creating
// the call when the CLI's tools/call arrived before steiner registered it. A
// new request supersedes a live handler: the generation advances, the old
// waiter is closed so that handler wakes stale, and the new handler takes over
// the call and any stored result. A retired id replays its kept claimed result
// when one is still held, and otherwise reports retired. Every attach and
// claim goes through the returned generation, so a superseded handler can never
// mutate the call or claim its result. The checks and waiter install share one
// lock, so a resolve can never slip between them.
func (h *claudeSubMCPHost) openCall(id string) claudeSubOpenResult {
	h.mu.Lock()
	opened := h.openCallLocked(id)
	h.mu.Unlock()
	if opened.recoveredKind != "" {
		slog.Warn("claude_subscription mcp tool call recovered", "tool_use_id", id, "kind", opened.recoveredKind)
	}
	return opened
}

func (h *claudeSubMCPHost) openCallLocked(id string) claudeSubOpenResult {
	if h.closed {
		return claudeSubOpenResult{state: claudeSubCallClosed}
	}
	call, ok := h.calls[id]
	if !ok {
		// A retired id is not reopened: it replays a kept claimed result, or
		// stays completed.
		if rec, retired := h.retired[id]; retired {
			if rec.claimed && rec.result != nil {
				result := *rec.result
				h.recovered++
				return claudeSubOpenResult{state: claudeSubCallReplay, replay: &result, recoveredKind: "replay"}
			}
			return claudeSubOpenResult{state: claudeSubCallRetired}
		}
		call = &claudeSubCall{id: id}
		h.calls[id] = call
	}
	kind := ""
	if call.owner {
		call.gen++
		if call.waiter != nil {
			close(call.waiter)
			call.waiter = nil
		}
		h.recovered++
		kind = "supersede"
	} else {
		call.gen++
	}
	call.owner = true
	call.opened = true
	if call.result != nil {
		return claudeSubOpenResult{state: claudeSubCallAcquired, call: call, gen: call.gen, recoveredKind: kind}
	}
	waiter := make(chan struct{})
	call.waiter = waiter
	return claudeSubOpenResult{state: claudeSubCallAcquired, call: call, waiter: waiter, gen: call.gen, recoveredKind: kind}
}

// claimResult consumes the result stored on a call the handler owns at gen and
// retires the call with the result kept for replay. It reports whether a
// result was present; false means the handler's generation is stale, the call
// was cancelled, or the host closed. A stale generation is a no-op that touches
// no state.
func (h *claudeSubMCPHost) claimResult(call *claudeSubCall, gen uint64) (claudeSubToolResult, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if call == nil || call.gen != gen {
		return claudeSubToolResult{}, false
	}
	r := call.result
	if r == nil {
		h.retireLocked(call)
		return claudeSubToolResult{}, false
	}
	if call.done {
		// settle already retired the call with this failure; keep it terminal
		// rather than replayable.
		call.result = nil
		return *r, true
	}
	h.retireClaimedLocked(call, *r)
	return *r, true
}

// retireClaimedLocked terminally ends a call whose handler claimed r, keeping r
// for a short replay window.
func (h *claudeSubMCPHost) retireClaimedLocked(call *claudeSubCall, r claudeSubToolResult) {
	call.done = true
	call.result = nil
	if h.calls[call.id] == call {
		delete(h.calls, call.id)
	}
	h.rememberClaimedLocked(call.id, r)
	if call.waiter != nil {
		close(call.waiter)
		call.waiter = nil
	}
}

// claudeSubResolveStatus is whether resolve stored the tool result.
type claudeSubResolveStatus int

const (
	// claudeSubResolveStored means the result is now on the live call.
	claudeSubResolveStored claudeSubResolveStatus = iota
	// claudeSubResolveDiscarded means the call was not live and took nothing.
	claudeSubResolveDiscarded
)

// resolve stores a tool result on the call and wakes a blocked handler, if any.
// It works whether it runs before or after the CLI's tools/call arrives. Only a
// call this host currently owns and is live accepts a result: a handle from
// another host, or one already retired or replaced by a reused id, is ignored
// without touching its waiter, so a late or foreign result can never be
// delivered to a cancelled or reused id. A discarded result is logged because
// its tool output never reaches the model.
func (h *claudeSubMCPHost) resolve(call *claudeSubCall, r claudeSubToolResult) claudeSubResolveStatus {
	if call == nil {
		claudeSubMCPLogDiscarded("", "no call")
		return claudeSubResolveDiscarded
	}
	h.mu.Lock()
	reason := ""
	switch {
	case call.done:
		reason = "done"
	case h.calls[call.id] != call:
		reason = "not live"
	case call.result != nil:
		reason = "already resolved"
	}
	if reason == "" {
		call.result = &r
		if call.waiter != nil {
			close(call.waiter)
			call.waiter = nil
		}
		h.mu.Unlock()
		return claudeSubResolveStored
	}
	h.mu.Unlock()
	claudeSubMCPLogDiscarded(call.id, reason)
	return claudeSubResolveDiscarded
}

// openCallIDs returns the ids of every call the host still holds live, so an
// interrupt can mark them as intentionally interrupted for the delivery audit.
func (h *claudeSubMCPHost) openCallIDs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	ids := make([]string, 0, len(h.calls))
	for id := range h.calls {
		ids = append(ids, id)
	}
	return ids
}

// cancelAll releases every live call as cancelled and drops stored results.
func (h *claudeSubMCPHost) cancelAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, call := range h.calls {
		h.retireLocked(call)
	}
}

// cancelCall retires a call whose handler at gen is no longer waiting (context
// done or host closed) and wakes it so it returns a cancelled result. A stale
// generation is a no-op, so an old handler cannot retire a superseded call.
func (h *claudeSubMCPHost) cancelCall(call *claudeSubCall, gen uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if call == nil || call.gen != gen {
		return
	}
	h.retireLocked(call)
}

// retireLocked terminally ends a call: it clears any stored result, drops the
// call from the live set, and wakes a blocked handler. Once retired the call can
// never accept a result, so a late resolve on its handle is discarded.
func (h *claudeSubMCPHost) retireLocked(call *claudeSubCall) {
	call.done = true
	call.result = nil
	if h.calls[call.id] == call {
		delete(h.calls, call.id)
		h.rememberRetiredLocked(call.id)
	}
	if call.waiter != nil {
		close(call.waiter)
		call.waiter = nil
	}
}

// settle fails every call that a tools/call opened for an id the model never
// issued. It runs once the turn's assistant message is fully decoded (or the
// turn ends without tool calls), so every tool_use the model issued has already
// been registered through beginCall.
//
// Race: the CLI sends the HTTP tools/call and the stdout tool_use on separate
// channels, so a tools/call for a legitimate id can open its call before
// beginCall runs. That call is left alone here, because its tool_use is
// registered during streaming, before the message is decoded. Only calls still
// unregistered at settle time are failed, so an early legitimate call is never
// failed. A failed call is retired, and its handler returns the failure at once.
func (h *claudeSubMCPHost) settle() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, call := range h.calls {
		if call.registered {
			continue
		}
		h.retireLocked(call)
		// retireLocked clears any stored result, so the failure is set after it.
		// claimResult reads it when the woken handler takes the result.
		call.result = &claudeSubToolResult{Text: "tool call id was not issued by the model", IsError: true}
	}
}

// hasOpenCalls reports whether the host holds a call without a stored result: a
// tool call of the current turn is still in flight, so the turn cannot be
// recovered without re-running or re-requesting it.
func (h *claudeSubMCPHost) hasOpenCalls() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, call := range h.calls {
		if call.result == nil {
			return true
		}
	}
	return false
}

// cancelUnresolved retires every live call that holds no stored result, except
// the handles in keep. A drained turn opened those calls and no result will ever
// reach them, so they must not survive into a later request. A call whose result
// is already stored is left alone: its handler can still claim it. Iterating
// while retireLocked deletes from the map is safe.
func (h *claudeSubMCPHost) cancelUnresolved(keep []claudeSubPendingCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
	kept := make(map[*claudeSubCall]struct{}, len(keep))
	for _, pending := range keep {
		kept[pending.Handle] = struct{}{}
	}
	for _, call := range h.calls {
		if call.result != nil {
			continue
		}
		if _, ok := kept[call]; ok {
			continue
		}
		h.retireLocked(call)
	}
}
