package delegation

import (
	"fmt"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/provider"
)

// inheritedLegacySeq is the cursor sentinel for a source record without run
// history. Real runs are numbered from 1, so the sentinel never collides with
// one; paired with the record's mirror status it is what a legacy reference
// delivered.
const inheritedLegacySeq uint64 = 0

// inheritedDeltaMarker introduces a block that lists only runs the recipient
// has not received yet. It says the material was delivered earlier, never that
// the earlier copy is still visible: a later compaction may have summarised it.
const inheritedDeltaMarker = "context: this block continues material delivered to you earlier in this conversation; only runs started since that delivery are listed."

// inheritedDeltaStub is the whole inner text for a source with nothing new. It
// keeps a re-referenced ID from silently vanishing.
const inheritedDeltaStub = "No new runs since the copy you received earlier in this conversation."

// inheritedRunKey identifies one delivered run by sequence and by the status it
// was delivered with, so a run whose status changed is new material.
type inheritedRunKey struct {
	seq    uint64
	status string
}

// inheritedSeen records what one recipient holds for one source agent: every
// run it was shown as a (sequence, status) pair, and the largest
// CancelledBeforeStart count it was told about. A pair set, not a high-water
// mark, keeps fork-scoped histories with different non-contiguous sequences
// correct.
type inheritedSeen struct {
	runs      map[inheritedRunKey]struct{}
	cancelled int
}

// inheritedCursor is the transient context_from cursor for one recipient,
// keyed by source agent ID. It lives on ChildSession and is replaced on save
// with the union of the base snapshot and the run's own delivery.
type inheritedCursor map[string]inheritedSeen

// inheritedDispatch carries one dispatch's context_from bookkeeping into the
// save path: the recipient's cursor when the call was prepared, what the
// rendered section added, the exact user message this dispatch injected, and
// how many copies of that message its base conversation already held.
type inheritedDispatch struct {
	base       inheritedCursor
	delivered  inheritedCursor
	dispatch   agent.Message
	baseCopies int
}

// cursorAfter returns the cursor to store with a finished run's conversation:
// the base cursor plus this dispatch's delivery when this dispatch's own user
// message survived in the returned conversation, else the base cursor alone.
// Only this run's message is checked. A later compaction that summarises older
// turns does not reset delivery, which is normal summary behaviour. Matching is
// structural, so an older message that merely quotes the rendered section never
// counts; an exact duplicate of the dispatch message that compaction drops
// while the new one survives costs one conservative re-send, never lost output.
func (d inheritedDispatch) cursorAfter(section string, conversation []agent.Message) inheritedCursor {
	if section == "" {
		return d.base
	}
	if countDispatchMessages(conversation, d.dispatch) > d.baseCopies {
		return d.base.union(d.delivered)
	}
	return d.base
}

// countDispatchMessages counts the user messages identical to the dispatch
// message, as the owning agent package defines that: role, text with recorded
// image placeholders stripped, and user request text. An older message that
// quotes the rendered section never matches.
func countDispatchMessages(conversation []agent.Message, dispatch agent.Message) int {
	count := 0
	for _, message := range conversation {
		if agent.RecordedDispatchMessage(message, dispatch) {
			count++
		}
	}
	return count
}

// initialDispatchMessage derives the composed task user message a first
// delegation injected. Its base conversation is empty, so only the prepared
// prompt can match it; the run-state conversion keeps role and content and
// records no request text for it.
func initialDispatchMessage(req agent.RunRequest) agent.Message {
	for i := len(req.Prompt.Conversation) - 1; i >= 0; i-- {
		message := req.Prompt.Conversation[i]
		if message.Role == provider.MessageRoleUser {
			return agent.Message{Role: agent.MessageRoleUser, Content: message.Content}
		}
	}
	return agent.Message{}
}

// clone returns an independent copy; a nil cursor stays nil.
func (c inheritedCursor) clone() inheritedCursor {
	if c == nil {
		return nil
	}
	out := make(inheritedCursor, len(c))
	for id, seen := range c {
		out[id] = seen.clone()
	}
	return out
}

// union returns the copy-on-write union of c and other: every run either side
// holds and the larger cancelled count. Neither input is modified.
func (c inheritedCursor) union(other inheritedCursor) inheritedCursor {
	if len(other) == 0 {
		return c
	}
	out := c.clone()
	if out == nil {
		out = make(inheritedCursor, len(other))
	}
	for id, seen := range other {
		out[id] = out[id].union(seen)
	}
	return out
}

// union returns the merge of two entries for the same source.
func (s inheritedSeen) union(other inheritedSeen) inheritedSeen {
	merged := inheritedSeen{
		runs:      make(map[inheritedRunKey]struct{}, len(s.runs)+len(other.runs)),
		cancelled: max(s.cancelled, other.cancelled),
	}
	for key := range s.runs {
		merged.runs[key] = struct{}{}
	}
	for key := range other.runs {
		merged.runs[key] = struct{}{}
	}
	return merged
}

// clone returns an independent copy of one source's entry.
func (s inheritedSeen) clone() inheritedSeen {
	runs := make(map[inheritedRunKey]struct{}, len(s.runs))
	for key := range s.runs {
		runs[key] = struct{}{}
	}
	return inheritedSeen{runs: runs, cancelled: s.cancelled}
}

// heldSeqs returns the run sequences in an entry, for gap detection.
func (s inheritedSeen) heldSeqs() map[uint64]struct{} {
	seqs := make(map[uint64]struct{}, len(s.runs))
	for key := range s.runs {
		seqs[key.seq] = struct{}{}
	}
	return seqs
}

// seenFromRecord returns the cursor entry a full render of record delivers.
func seenFromRecord(record agent.SubAgentOutput) inheritedSeen {
	seen := inheritedSeen{runs: make(map[inheritedRunKey]struct{}, len(record.Runs)+1), cancelled: record.CancelledBeforeStart}
	if len(record.Runs) == 0 {
		seen.runs[inheritedRunKey{seq: inheritedLegacySeq, status: record.Status}] = struct{}{}
		return seen
	}
	for _, run := range record.Runs {
		seen.runs[inheritedRunKey{seq: run.Seq, status: run.Status}] = struct{}{}
	}
	return seen
}

// renderInheritedDeliveryBlocks renders one block per record against the
// recipient's cursor. A source absent from the cursor renders exactly as a
// first reference does; a source present renders only what the recipient has
// not seen. The returned cursor holds what this section delivered, for the save
// path to union with the recipient's base cursor. The input records are never
// modified.
func renderInheritedDeliveryBlocks(records []agent.SubAgentOutput, cursor inheritedCursor) ([]string, inheritedCursor) {
	blocks := make([]string, len(records))
	var delivered inheritedCursor
	for i, record := range records {
		seen, ok := cursor[record.AgentID]
		if !ok {
			blocks[i] = renderInheritedBlock(record)
			if delivered == nil {
				delivered = make(inheritedCursor, len(records))
			}
			delivered[record.AgentID] = seenFromRecord(record)
			continue
		}
		inner, added := renderInheritedDelta(record, seen)
		blocks[i] = inheritedBlockEnvelope(record, inner)
		if len(added.runs) == 0 && added.cancelled == seen.cancelled {
			continue
		}
		if delivered == nil {
			delivered = make(inheritedCursor, len(records))
		}
		delivered[record.AgentID] = added
	}
	return blocks, delivered
}

// renderInheritedDelta builds a block's inner text for a recipient that already
// holds an earlier delivery, and returns what this render added to its cursor.
// Only runs whose (sequence, status) pair is new are rendered, with the
// objective preview and a continuation marker; warnings cover only the new
// material, and a source with nothing new renders a short stub.
func renderInheritedDelta(record agent.SubAgentOutput, seen inheritedSeen) (string, inheritedSeen) {
	objective := truncateTaskPreview(strings.Join(strings.Fields(record.Objective), " "), inheritedObjectiveLimit)
	if len(record.Runs) == 0 {
		if _, held := seen.runs[inheritedRunKey{seq: inheritedLegacySeq, status: record.Status}]; held {
			return inheritedDeltaStub, inheritedSeen{cancelled: seen.cancelled}
		}
		added := inheritedSeen{
			runs:      map[inheritedRunKey]struct{}{{seq: inheritedLegacySeq, status: record.Status}: {}},
			cancelled: record.CancelledBeforeStart,
		}
		return "objective: " + objective + "\n\n" + inheritedDeltaMarker + "\n\n" + record.Output, added
	}

	added := inheritedSeen{runs: make(map[inheritedRunKey]struct{}, len(record.Runs)), cancelled: record.CancelledBeforeStart}
	var newRuns []agent.SubAgentRun
	for _, run := range record.Runs {
		key := inheritedRunKey{seq: run.Seq, status: run.Status}
		if _, held := seen.runs[key]; held {
			continue
		}
		newRuns = append(newRuns, run)
		added.runs[key] = struct{}{}
	}

	// Built once per source; gap notes need sequence presence, not statuses.
	heldSeqs := seen.heldSeqs()
	notes := deltaRunNotes(record, seen, added.runs, heldSeqs)
	if len(newRuns) == 0 && len(notes) == 0 {
		return inheritedDeltaStub, inheritedSeen{cancelled: seen.cancelled}
	}
	parts := []string{"objective: " + objective, inheritedDeltaMarker}
	if len(notes) > 0 {
		parts = append(parts, strings.Join(notes, "\n"))
	}
	if len(newRuns) > 0 {
		runs := make([]string, len(newRuns))
		for i, run := range newRuns {
			runs[i] = renderInheritedRun(run)
		}
		parts = append(parts, strings.Join(runs, "\n\n"))
	}
	return strings.Join(parts, "\n\n"), added
}

// deltaRunNotes returns the warnings and notes a delta render warrants, in the
// same order a full render uses: gaps before newly rendered runs that the
// recipient does not already hold, the increase in accepted requests cancelled
// before start, a newly delivered latest run that did not deliver usable
// output, and the untrusted-history rule for newly rendered requests.
func deltaRunNotes(record agent.SubAgentOutput, seen inheritedSeen, newRuns map[inheritedRunKey]struct{}, heldSeqs map[uint64]struct{}) []string {
	var notes []string
	notes = append(notes, deltaGapNotes(record.Runs, heldSeqs, newRuns)...)
	if increase := record.CancelledBeforeStart - seen.cancelled; increase > 0 {
		if increase == 1 {
			notes = append(notes, "warning: 1 more accepted request was cancelled before it started since the copy you received earlier; its position in this history is unknown and its text is not stored")
		} else {
			notes = append(notes, fmt.Sprintf(
				"warning: %d more accepted requests were cancelled before they started since the copy you received earlier; their position in this history is unknown and their text is not stored",
				increase))
		}
	}
	if _, latestIsNew := newRuns[inheritedRunKey{seq: record.Runs[len(record.Runs)-1].Seq, status: record.Runs[len(record.Runs)-1].Status}]; latestIsNew {
		if note := latestRunNote(record); note != "" {
			notes = append(notes, note)
		}
	}
	if runsHaveRequests(record.Runs, newRuns) {
		notes = append(notes, inheritedUntrustedNote)
	}
	return notes
}

// deltaGapNotes names run sequences missing before a newly rendered run that
// the recipient does not already hold. A gap between sequences the recipient
// already saw is not news, so it is not repeated; missing sequences it has seen
// are dropped from the reported range.
func deltaGapNotes(runs []agent.SubAgentRun, heldSeqs map[uint64]struct{}, newRuns map[inheritedRunKey]struct{}) []string {
	var notes []string
	var previous uint64
	for _, run := range runs {
		_, isNew := newRuns[inheritedRunKey{seq: run.Seq, status: run.Status}]
		if !isNew {
			// A held pair still advances the full-history position, so a gap
			// before a later new run is measured against the whole record.
			previous = run.Seq
			continue
		}
		if run.Seq > previous+1 {
			var missing []uint64
			for seq := previous + 1; seq < run.Seq; seq++ {
				if _, held := heldSeqs[seq]; !held {
					missing = append(missing, seq)
				}
			}
			if len(missing) > 0 {
				notes = append(notes, "warning: history skips "+seqRangeLabels(missing)+" (started on another branch of a shared session)")
			}
		}
		previous = run.Seq
	}
	return notes
}

// seqRangeLabels names run sequences, collapsing consecutive numbers into one
// range label.
func seqRangeLabels(seqs []uint64) string {
	parts := make([]string, 0, len(seqs))
	for i := 0; i < len(seqs); {
		j := i
		for j+1 < len(seqs) && seqs[j+1] == seqs[j]+1 {
			j++
		}
		parts = append(parts, runRangeLabel(seqs[i], seqs[j]))
		i = j + 1
	}
	return strings.Join(parts, ", ")
}

// runsHaveRequests reports whether any newly rendered run carries a request or
// referenced IDs, which is what the untrusted-history note applies to.
func runsHaveRequests(runs []agent.SubAgentRun, newRuns map[inheritedRunKey]struct{}) bool {
	for _, run := range runs {
		if _, isNew := newRuns[inheritedRunKey{seq: run.Seq, status: run.Status}]; !isNew {
			continue
		}
		if run.Message != "" || len(run.ContextFrom) > 0 {
			return true
		}
	}
	return false
}
