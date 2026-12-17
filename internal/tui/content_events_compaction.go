package tui

import (
	"fmt"

	"github.com/luispabon/steiner/internal/output"
)

func (b *contentBuffer) handleCompactionDiagnostics(payload output.ContextCompactionEvent) {
	if payload.Severity == "compacting" {
		b.upsertCompactionBanner(compactionBannerData{
			label:                "Compacting",
			subtitle:             "summarizing context",
			finished:             false,
			startTime:            b.nowNanos(),
			compactionCount:      payload.CompactionCount,
			compactionModel:      payload.CompactionModel,
			compactionModelAlias: payload.CompactionModelAlias,
			fallbackStatus:       payload.FallbackStatus,
			fallbackReason:       payload.FallbackReason,
		})
		return
	}
	if payload.Severity == "skipped" {
		b.upsertCompactionBanner(compactionBannerData{
			label:                "Compaction skipped",
			subtitle:             "skipped: no stage applied",
			finished:             true,
			skipped:              true,
			compactionCount:      payload.CompactionCount,
			compactionModel:      payload.CompactionModel,
			compactionModelAlias: payload.CompactionModelAlias,
			fallbackStatus:       payload.FallbackStatus,
			fallbackReason:       payload.FallbackReason,
		})
		return
	}

	summarized := payload.SummarizedMessages
	summary := "context compacted"
	switch {
	case payload.SummaryTitle != "":
		summary = payload.SummaryTitle
	case summarized > 0:
		summary = fmt.Sprintf("%d messages summarized into 1", summarized)
	}

	b.upsertCompactionBanner(compactionBannerData{
		label:                    "Context compacted",
		subtitle:                 summary,
		finished:                 true,
		summary:                  summary,
		summarizedMessages:       summarized,
		compactionCount:          payload.CompactionCount,
		retainedMessages:         payload.RetainedMessages,
		retainedUnits:            payload.RetainedUnits,
		retainedUserMessages:     payload.RetainedUserMessages,
		retainedSubAgentResults:  payload.RetainedSubAgentResults,
		requestBlock:             payload.RequestBlock,
		requestBlockBytes:        payload.RequestBlockBytes,
		mode:                     payload.Mode,
		beforeTokens:             payload.BeforePromptTokens,
		beforePct:                payload.BeforeUsagePercent,
		afterTokens:              payload.AfterPromptTokens,
		afterPct:                 payload.AfterUsagePercent,
		summaryTitle:             payload.SummaryTitle,
		summaryBytes:             payload.SummaryBytes,
		summaryTokenBudget:       payload.SummaryTokenBudget,
		contextWindow:            payload.ContextWindow,
		thresholdTokens:          payload.CompactionThresholdTokens,
		compactionThreshold:      payload.CompactionThreshold,
		thresholdAchieved:        payload.ThresholdAchieved,
		truncated:                payload.Truncated,
		elapsed:                  finishElapsed(b, b.nowNanos()),
		cacheReadTokens:          payload.CacheReadTokens,
		inputTokens:              payload.InputTokens,
		cacheCreateTokens:        payload.CacheCreateTokens,
		cacheReportedInputTokens: payload.CacheReportedInputTokens,
		compactionModel:          payload.CompactionModel,
		compactionModelAlias:     payload.CompactionModelAlias,
		fallbackStatus:           payload.FallbackStatus,
		fallbackReason:           payload.FallbackReason,
	})
}

// finishElapsed returns a formatted elapsed string using the startTime from the
// most recent in-progress compaction banner, searching backward across all
// segments. Falls back gracefully when no timing data is available (e.g. replayed history).
func finishElapsed(b *contentBuffer, nowNano int64) string {
	for i := len(b.segments) - 1; i >= 0; i-- {
		seg := &b.segments[i]
		if seg.kind != segmentCompactionBanner || seg.compactionData == nil || seg.compactionData.finished {
			continue
		}
		if seg.compactionData.startTime == 0 {
			// No wall-clock start time available (replayed history); skip elapsed.
			return ""
		}
		return formatElapsed(seg.compactionData.startTime, nowNano)
	}
	return ""
}

// HasActiveCompactions reports whether any compaction banner segment is currently
// in progress (not yet finished).
func (b *contentBuffer) HasActiveCompactions() bool {
	for i := range b.segments {
		seg := &b.segments[i]
		if seg.kind == segmentCompactionBanner && seg.compactionData != nil && !seg.compactionData.finished {
			return true
		}
	}
	return false
}

// AdvanceCompactionSpinners increments the spinnerFrame on every in-progress
// compaction banner segment and marks each one renderDirty.
func (b *contentBuffer) AdvanceCompactionSpinners() {
	for i := range b.segments {
		seg := &b.segments[i]
		if seg.kind == segmentCompactionBanner && seg.compactionData != nil && !seg.compactionData.finished {
			seg.compactionData.spinnerFrame = (seg.compactionData.spinnerFrame + 1) % len(spinnerFrames)
			seg.renderDirty = true
			b.gen++
		}
	}
}

func (b *contentBuffer) upsertCompactionBanner(data compactionBannerData) {
	for i := len(b.segments) - 1; i >= 0; i-- {
		seg := &b.segments[i]
		if seg.kind != segmentCompactionBanner || seg.compactionData == nil || seg.compactionData.finished {
			continue
		}
		// Found an unfinished banner; unconditionally preserve its original startTime
		// so elapsed time is measured from the first progress event, not the latest.
		// The user's expansion state survives live updates and the finish event.
		oldStartTime := seg.compactionData.startTime
		oldExpanded := seg.compactionData.expanded
		replacement := data
		replacement.startTime = oldStartTime
		replacement.expanded = oldExpanded
		seg.compactionData = &replacement
		seg.renderDirty = true
		b.gen++
		return
	}
	// No unfinished banner found; create a new one.
	replacement := data
	b.segments = append(b.segments, contentSegment{
		kind:           segmentCompactionBanner,
		compactionData: &replacement,
		renderDirty:    true,
	})
}
