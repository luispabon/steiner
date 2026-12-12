package delegation

// ResetForNewConversation resets all conversation-scoped delegation state:
// child-session bookkeeping and advisor budgets. Child ID sequences and
// tool-call trace writers are not process state: each runtime epoch's
// Supervisor owns them, so replacing that runtime releases them. Replacing the
// runtime is the caller's job; this helper only resets the stores it is given.
// Call on conversation boundaries that discard the prior conversation
// (currently: /clear). Do NOT call on fork or session-picker load — those
// preserve or restore child continuity, and resetting there can collide
// with IDs that follow_ups still reference.
func ResetForNewConversation(sessions *SessionStore, budgets *AdvisorBudgetStore) {
	if sessions != nil {
		sessions.Reset()
	}
	if budgets != nil {
		budgets.Reset()
	}
}
