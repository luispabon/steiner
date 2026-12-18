package provider

// claudeSubRetired records one completed tool-use id. A claimed id and its
// result are kept for a short replay window so a CLI retry gets the result
// instead of an error; isError is kept for the delivery audit.
type claudeSubRetired struct {
	claimed bool
	isError bool
	result  *claudeSubToolResult
}

// forgetRetiredLocked drops an earlier completed id when a fresh call reuses
// the raw id, so its old stored result cannot replay for the new call.
func (h *claudeSubMCPHost) forgetRetiredLocked(id string) {
	if _, ok := h.retired[id]; !ok {
		return
	}
	delete(h.retired, id)
	h.retiredOrder = claudeSubRemoveID(h.retiredOrder, id)
	h.replayOrder = claudeSubRemoveID(h.replayOrder, id)
}

func claudeSubRemoveID(ids []string, id string) []string {
	out := make([]string, 0, len(ids))
	for _, v := range ids {
		if v != id {
			out = append(out, v)
		}
	}
	return out
}

// rememberRetiredLocked records a completed unclaimed id, forgetting the oldest
// one once claudeSubRetiredMax ids are held. Its result field is cleared, so
// repeats report the id as already completed.
func (h *claudeSubMCPHost) rememberRetiredLocked(id string) {
	if _, ok := h.retired[id]; ok {
		return
	}
	if len(h.retiredOrder) == claudeSubRetiredMax {
		delete(h.retired, h.retiredOrder[0])
		h.retiredOrder = h.retiredOrder[1:]
	}
	h.retired[id] = claudeSubRetired{}
	h.retiredOrder = append(h.retiredOrder, id)
}

// rememberClaimedLocked records a claimed id with its result and keeps it in
// the newest claudeSubReplayMax replay order, clearing the oldest stored
// result beyond that bound. The id stays in the retired table.
func (h *claudeSubMCPHost) rememberClaimedLocked(id string, r claudeSubToolResult) {
	if _, ok := h.retired[id]; !ok {
		h.rememberRetiredLocked(id)
	}
	rec := h.retired[id]
	if rec.claimed {
		h.replayOrder = claudeSubRemoveID(h.replayOrder, id)
	}
	rec.claimed = true
	rec.isError = r.IsError
	stored := r
	rec.result = &stored
	h.retired[id] = rec
	h.replayOrder = append(h.replayOrder, id)
	h.trimReplayLocked()
}

// trimReplayLocked bounds the stored claimed results to claudeSubReplayMax.
func (h *claudeSubMCPHost) trimReplayLocked() {
	for len(h.replayOrder) > claudeSubReplayMax {
		oldest := h.replayOrder[0]
		h.replayOrder = h.replayOrder[1:]
		rec, ok := h.retired[oldest]
		if !ok {
			continue
		}
		rec.result = nil
		h.retired[oldest] = rec
	}
}

// clearStoredResultsLocked drops every replayable result so a closed host holds
// no result contents.
func (h *claudeSubMCPHost) clearStoredResultsLocked() {
	for id, rec := range h.retired {
		if rec.result != nil {
			rec.result = nil
			h.retired[id] = rec
		}
	}
	h.replayOrder = nil
}

// takeRecovered returns and resets the count of supersede and replay events.
func (h *claudeSubMCPHost) takeRecovered() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := h.recovered
	h.recovered = 0
	return n
}

// setOnRecovered installs the callback callTool invokes when a superseded or
// replayed call hands the CLI a result.
func (h *claudeSubMCPHost) setOnRecovered(fn func(id string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.onRecovered = fn
}

// noteRecoveredDelivery reports that a superseded or replayed tools/call
// delivered the result for id. The callback is read under h.mu and runs
// outside it, so the audit's lock never nests inside h.mu.
func (h *claudeSubMCPHost) noteRecoveredDelivery(id string) {
	h.mu.Lock()
	fn := h.onRecovered
	h.mu.Unlock()
	if fn != nil {
		fn(id)
	}
}
