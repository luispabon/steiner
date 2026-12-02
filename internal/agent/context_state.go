package agent

import (
	"context"

	"github.com/luispabon/steiner/internal/provider"
)

// ContextState holds durable agent state that must survive compaction.
type ContextState struct {
	RecentToolCalls []string
	TurnCount       int
}

// Clone returns a deep copy of the context state.
func (s ContextState) Clone() ContextState {
	next := ContextState{
		RecentToolCalls: cloneStrings(s.RecentToolCalls),
		TurnCount:       s.TurnCount,
	}
	return next
}

func cloneStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, len(items))
	copy(out, items)
	return out
}

type conversationSnapshotContextKey struct{}

// WithConversationSnapshot returns a context carrying a cloned provider-message
// snapshot for tool-adjacent consumers. A trailing in-flight tool turn is kept raw, so its calls may be unanswered
// and that tail is not provider-replay-safe; it is meant for flattening consumers
// such as the advisor.
func WithConversationSnapshot(ctx context.Context, snapshot []provider.Message) context.Context {
	return context.WithValue(ctx, conversationSnapshotContextKey{}, provider.CloneMessages(snapshot))
}

// ConversationSnapshotFromContext returns a cloned snapshot when present. A
// trailing in-flight tool turn is kept raw, so its calls may be unanswered and
// that tail is not provider-replay-safe; it is meant for flattening consumers such as the advisor.
func ConversationSnapshotFromContext(ctx context.Context) ([]provider.Message, bool) {
	snapshot, ok := ctx.Value(conversationSnapshotContextKey{}).([]provider.Message)
	if !ok {
		return nil, false
	}
	return provider.CloneMessages(snapshot), true
}
