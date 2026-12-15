package interactive

import (
	"context"
	"errors"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

// manualCompaction returns the compaction the driver runs when it is next not
// generating. The compaction only ever adds a lineage generation to the
// driver's own lineage, so earlier generations survive. A failed or empty
// compaction leaves the conversation as it was. A compaction that applied no
// stage keeps the conversation and generation IDs, but still drops backend
// state the runner reported as cleared, or that a confirmed backend retirement
// invalidated.
func (s *Session) manualCompaction(drv *agent.ConversationDriver, steering string) func(context.Context, []agent.Message) ([]agent.Message, agent.ConversationLineage, error) {
	return func(ctx context.Context, conversation []agent.Message) ([]agent.Message, agent.ConversationLineage, error) {
		lineage := drv.Snapshot().Lineage
		lastMainRequest := drv.LastMainRequest()
		compacted, cleared, ok := s.compactConversation(ctx, conversation, lineage, lastMainRequest, steering)
		if cleared {
			// The provider retired the live transcript this generation was summarized
			// from, so its stored state must go even when no stage applied.
			lineage = lineage.WithoutLatestBackendState()
		}
		// Match the in-loop overwrite rule: a failed or not-applied attempt
		// clears any seed an earlier applied compaction left behind.
		s.mu.Lock()
		s.historyCompacted = ok
		s.mu.Unlock()
		if !ok {
			return conversation, lineage, nil
		}
		prefix, rest := splitSummaryPrefix(compacted)
		lineage = lineage.WithNewGeneration(prefix, rest)
		return lineage.FullMessages(), lineage, nil
	}
}

// withCompactionDone wraps a queued compaction so done runs on the driver
// goroutine after the compaction finishes, including when it compacts nothing
// or is cancelled.
func withCompactionDone(fn func(context.Context, []agent.Message) ([]agent.Message, agent.ConversationLineage, error), done func()) func(context.Context, []agent.Message) ([]agent.Message, agent.ConversationLineage, error) {
	if done == nil {
		return fn
	}
	return func(ctx context.Context, conversation []agent.Message) ([]agent.Message, agent.ConversationLineage, error) {
		defer done()
		return fn(ctx, conversation)
	}
}

// compactConversation runs one manual compaction. It reports the new
// conversation, whether the provider cleared the lineage's latest backend state,
// and whether a compaction stage applied. A compaction that applied nothing
// reports false, so the caller keeps its conversation and generation IDs. An
// error leaves the lineage unchanged and reports cleared false: a clear the
// runner reported before the error is not surfaced. The one exception is an
// error reporting a confirmed backend retirement: that state is already gone,
// so the clear is reported and the caller drops it.
func (s *Session) compactConversation(ctx context.Context, conversation []agent.Message, lineage agent.ConversationLineage, lastMainRequest agent.LastMainRequest, steering string) ([]agent.Message, bool, bool) {
	if len(conversation) == 0 {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", "No conversation to compact."))
		return nil, false, false
	}
	if !manualCompactionHasSource(conversation) {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", "Nothing to compact yet; need at least two conversation turns."))
		return nil, false, false
	}

	compacted, cleared, applied, err := s.runManualCompaction(ctx, s.CurrentModelAlias(), s.compactRunner(conversation, lineage, lastMainRequest, steering))
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.emitCompactError(err)
		}
		// A confirmed retirement means the provider already discarded the state
		// this generation was issued against, so it must go even though the
		// compaction failed. Any other error's clear report stays untrusted.
		return nil, provider.BackendStateRetired(err), false
	}
	return compacted, cleared, applied
}
