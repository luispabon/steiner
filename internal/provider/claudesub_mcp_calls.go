package provider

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
	call := &claudeSubCall{id: id, registered: true}
	h.calls[id] = call
	return call
}

// openCall gives this tools/call handler ownership of the call for id, creating
// the call when the CLI's tools/call arrived before steiner registered it. A
// call already owned by another handler is a duplicate: ownership persists from
// registration until the handler consumes a resolved result or retires the
// call, so a duplicate cannot race in and claim the original's result. When a
// result is already stored it returns a nil waiter and the caller must take the
// result with claimResult; otherwise it returns the waiter to block on. The
// ownership check and the waiter install share one lock, so a resolve can never
// slip between the readiness check and the block.
func (h *claudeSubMCPHost) openCall(id string) (*claudeSubCall, chan struct{}, claudeSubCallState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil, claudeSubCallClosed
	}
	call, ok := h.calls[id]
	if !ok {
		// A retired id is not reopened: the call it named already completed.
		if _, retired := h.retired[id]; retired {
			return nil, nil, claudeSubCallRetired
		}
		call = &claudeSubCall{id: id}
		h.calls[id] = call
	}
	if call.owner {
		return nil, nil, claudeSubCallDuplicate
	}
	call.owner = true
	if call.result != nil {
		return call, nil, claudeSubCallAcquired
	}
	waiter := make(chan struct{})
	call.waiter = waiter
	return call, waiter, claudeSubCallAcquired
}

// claimResult consumes the result stored on a call the handler owns and retires
// the call. It reports whether a result was present; false means the call was
// cancelled or the host closed.
func (h *claudeSubMCPHost) claimResult(call *claudeSubCall) (claudeSubToolResult, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := call.result
	h.retireLocked(call)
	if r == nil {
		return claudeSubToolResult{}, false
	}
	return *r, true
}

// resolve stores a tool result on the call and wakes a blocked handler, if any.
// It works whether it runs before or after the CLI's tools/call arrives. Only a
// call this host currently owns and is live accepts a result: a handle from
// another host, or one already retired or replaced by a reused id, is ignored
// without touching its waiter, so a late or foreign result can never be
// delivered to a cancelled or reused id.
func (h *claudeSubMCPHost) resolve(call *claudeSubCall, r claudeSubToolResult) {
	if call == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if call.done || h.calls[call.id] != call || call.result != nil {
		return
	}
	call.result = &r
	if call.waiter != nil {
		close(call.waiter)
		call.waiter = nil
	}
}

// cancelAll releases every live call as cancelled and drops stored results.
func (h *claudeSubMCPHost) cancelAll() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, call := range h.calls {
		h.retireLocked(call)
	}
}

// cancelCall retires a call whose handler is no longer waiting (context done or
// host closed) and wakes it so it returns a cancelled result.
func (h *claudeSubMCPHost) cancelCall(call *claudeSubCall) {
	h.mu.Lock()
	defer h.mu.Unlock()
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

// rememberRetiredLocked records a completed id, forgetting the oldest one once
// claudeSubRetiredMax ids are held.
func (h *claudeSubMCPHost) rememberRetiredLocked(id string) {
	if _, ok := h.retired[id]; ok {
		return
	}
	if len(h.retiredOrder) == claudeSubRetiredMax {
		delete(h.retired, h.retiredOrder[0])
		h.retiredOrder = h.retiredOrder[1:]
	}
	h.retired[id] = struct{}{}
	h.retiredOrder = append(h.retiredOrder, id)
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
