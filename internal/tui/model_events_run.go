package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

// applyRunStartedEvent resets per-run state and shows the run as starting. Each
// runner invocation emits a started and a finished pair, including compaction
// runs, so a start marks the fallback root turn until it finishes.
func (m *Model) applyRunStartedEvent(payload output.RunStartedEvent) {
	m.rootTurnActive = true
	m.imageDeliveryWarningAttempt = ""
	m.evaluateSessionWork()
	m.interruptPending = false
	m.setCompaction(compactionState{})
	if payload.MaxTurns > 0 {
		m.sidebar.maxTurns = payload.MaxTurns
	}
	m.status.mode = "running"
	m.activity = m.activity.waiting("starting run", strings.TrimSpace(payload.Model))
}

// applyRunFinishedEvent shows the finished run and clears terminal state. It
// ends the fallback root turn and any latched compaction run, but a driver still
// reporting generating keeps the runtime advancing, because this event can
// arrive between chained runs.
func (m *Model) applyRunFinishedEvent(payload output.RunFinishedEvent) {
	m.rootTurnActive = false
	if !m.oneshotRunning {
		m.pendingVisionChangeDuringTurn = false
	}
	if !m.oneshotRunning && strings.TrimSpace(m.currentModelAlias) != "" {
		m.ordinaryModelAlias = m.currentModelAlias
	}
	m.compactionRunActive = false
	m.evaluateSessionWork()
	m.status.mode = strings.TrimSpace(payload.Reason)
	m.activity = m.activity.static("run finished", strings.TrimSpace(payload.Reason))
	m.activity.retry = ""
	m.applyConversationLabel()
	m.resetTopLevelTerminalState(true)
}

// applyStopReasonEvent shows a stopped run and clears terminal state. A root
// stop ends the fallback root turn and any latched compaction run, because a
// failed compaction can stop without a terminal diagnostic. While the driver
// still reports generating the runtime keeps advancing, because a stop can
// arrive between chained runs; the runtime ends when the driver settles to
// waiting or idle.
func (m *Model) applyStopReasonEvent(payload output.StopReasonEvent) {
	m.rootTurnActive = false
	if !m.oneshotRunning {
		m.pendingVisionChangeDuringTurn = false
	}
	if !m.oneshotRunning && strings.TrimSpace(m.currentModelAlias) != "" {
		m.ordinaryModelAlias = m.currentModelAlias
	}
	m.compactionRunActive = false
	m.evaluateSessionWork()
	m.status.mode = strings.TrimSpace(payload.Reason)
	m.activity = m.activity.static("stopped", strings.TrimSpace(payload.Reason))
	m.activity.retry = ""
	if payload.Error != "" {
		m.stopErrorShown = true
	}
	m.applyConversationLabel()
	m.resetTopLevelTerminalState(true)
}

// applyConversationWarningEvent shows a failed save or compaction as a warning
// notice. A failed run is an error notice, unless a stop reason error already
// reported the failure.
func (m *Model) applyConversationWarningEvent(payload output.ConversationWarningEvent) {
	if payload.Kind != output.ConversationWarningKindRun {
		m.content.AppendNotice(noticeWarn, payload.Message, "")
		return
	}
	if m.consumeImageDeliveryRunWarning(payload.Message) {
		return
	}
	if !m.stopErrorShown {
		m.content.AppendNotice(noticeError, payload.Message, "")
	}
}

// applyModelCallFinishedEvent records the model call result and its timings.
func (m *Model) applyModelCallFinishedEvent(payload output.ModelCallFinishedEvent) {
	detail := strings.TrimSpace(payload.FinishReason)
	if detail == "" && payload.CompletionTokens > 0 {
		detail = fmt.Sprintf("%d tokens", payload.CompletionTokens)
	}
	m.activity = m.activity.static("model call complete", detail)
	m.activity.retry = ""
	m.sidebar.perfDurationMs = payload.DurationMs
	m.sidebar.perfTTFTMs = payload.TTFTMs
	m.sidebar.perfOutputTPS = payload.OutputTPS
	// Only a live successful main call carries an estimate. A failed or
	// cancelled call reports no cache deadline, a replayed one describes a past
	// run, and a oneshot phase runs against its own prompt cache.
	if !m.devLog.replaying && !m.oneshotRunning && payload.Success {
		m.promptCacheColdAt = payload.CacheColdAt
		m.syncPromptCacheAt(time.Now())
	}
}

// applyAPIResponseEvent shows the API response as received.
func (m *Model) applyAPIResponseEvent(payload output.APIResponseEvent) {
	detail := strings.TrimSpace(payload.FinishReason)
	m.activity = m.activity.waiting("receiving response", detail)
}
