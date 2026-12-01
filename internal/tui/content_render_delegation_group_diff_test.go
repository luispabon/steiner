package tui

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/luispabon/steiner/internal/output"
)

// groupDiffStep applies one scripted event or state change to the model.
type groupDiffStep struct {
	name  string
	apply func(m *Model) *Model
}

// setMixedEntryCollapsed sets one card's collapse state through the same
// dirtying path the toggle uses.
func setMixedEntryCollapsed(m *Model, agentID string, collapsed bool) {
	for _, dd := range mixedEntries(m) {
		if dd.agentID == agentID {
			dd.collapsed = collapsed
			m.content.dirtyDelegationCard(dd)
		}
	}
}

// pinSegmentTimestamps gives every transcript segment one fixed time so the
// cached render and the fresh replay agree: segment timestamps come from the
// event construction time, which a test cannot freeze.
func pinSegmentTimestamps(m *Model) *Model {
	pinned := time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC)
	for i := range m.content.segments {
		m.content.segments[i].timestamp = pinned
	}
	return m
}

// appendStandaloneCompletedDelegation adds one completed delegation with no
// group label and no sub-agent scope, the same card populateLongTranscript adds
// to its sixth message. It keeps a standalone delegation outside the group in
// the reference transcript without paying for five more markdown messages.
func appendStandaloneCompletedDelegation(m *Model, agentID string) *Model {
	occ := agentOcc(agentID)
	m = updateModelDirect(m, runtimeEventMsg{Event: output.NewDelegationStartedEvent(occ, "investigate "+agentID, "", "")})
	return updateModelDirect(m, runtimeEventMsg{Event: output.NewDelegationCompleteEvent(output.DelegationCompleteParams{
		DelegationOccurrence: occ, Status: "complete", TurnCount: 3, TokenCount: 900, ToolCallCount: 4,
		Output: "finding about the module",
	})})
}

// groupDiffScript covers tick, progress, transcript, completion, failure,
// expand and collapse, width, theme, jump flash and a late group
// label. Each step is replayed from scratch to build the reference render.
func groupDiffScript() []groupDiffStep {
	complete := func(m *Model, callID, agentID, status string) *Model {
		return updateModelDirect(m, runtimeEventMsg{Event: output.NewDelegationCompleteEvent(output.DelegationCompleteParams{
			DelegationOccurrence: callOcc(callID, agentID), Status: status, TurnCount: 3, TokenCount: 900, ToolCallCount: 4,
			Output: "finding about the module",
		})})
	}
	return []groupDiffStep{
		// Six transcript messages normally, one under -race. Every reference
		// replay rebuilds this transcript, and its length is not what the group
		// caches under test depend on. The sixth message carries a standalone
		// completed delegation, so the race build adds that card explicitly;
		// either way the transcript keeps non-group segments whose joined blocks
		// can go stale.
		{"transcript", func(m *Model) *Model {
			m = populateLongTranscript(m, int(raceSeeds(6)))
			if raceEnabled {
				m = appendStandaloneCompletedDelegation(m, "done_5")
			}
			return pinSegmentTimestamps(m)
		}},
		{"group start", func(m *Model) *Model {
			for j := 0; j < 3; j++ {
				m = appendMixedChild(m, j, false)
			}
			return m
		}},
		{"progress", func(m *Model) *Model { return appendMixedChildWork(m, "child-1", "call_child-1") }},
		{"tick", func(m *Model) *Model {
			m.content.AdvanceDelegationSpinners()
			m.content.AdvanceDelegationSpinners()
			return m
		}},
		{"complete", func(m *Model) *Model { return complete(m, "call_child-0", "child-0", "complete") }},
		{"failed", func(m *Model) *Model { return complete(m, "call_child-2", "child-2", "failed") }},
		{"expand settled", func(m *Model) *Model {
			setMixedEntryCollapsed(m, "child-0", false)
			return m
		}},
		{"collapse settled", func(m *Model) *Model {
			setMixedEntryCollapsed(m, "child-0", true)
			return m
		}},
		{"append settled member", func(m *Model) *Model { return appendMixedChild(m, 3, true) }},
		{"theme", func(m *Model) *Model {
			// Re-render every segment under the new styles. Without this the
			// untouched non-group segments keep the old colours (pre-existing).
			m.content.styles = testStyles("#ff8800")
			for i := range m.content.segments {
				m.content.segments[i].renderDirty = true
			}
			m.content.gen++
			return m
		}},
		{"jump flash", func(m *Model) *Model {
			dd := mixedEntries(m)[0]
			m.content.jumpFlash = jumpFlashState{dd: dd, on: true}
			m.content.dirtyDelegationCard(dd)
			return m
		}},
		{"jump flash off", func(m *Model) *Model {
			dd := mixedEntries(m)[0]
			m.content.jumpFlash = jumpFlashState{}
			m.content.dirtyDelegationCard(dd)
			return m
		}},
		{"late label child", func(m *Model) *Model {
			callID := "call_child-4"
			m = updateModelDirect(m, runtimeEventMsg{Event: output.NewToolCallStartedEvent(1, "sub_agent", callID, subAgentArgs(""))})
			return updateModelDirect(m, runtimeEventMsg{Event: output.WithAgentScope(output.NewDelegationStartedEvent(callOcc(callID, "child-4"), "explore part child-4", "", "explore"), "child-4")})
		}},
		{"late label bind", func(m *Model) *Model {
			return updateModelDirect(m, runtimeEventMsg{Event: output.NewDelegationAcceptedEvent(callOcc("call_child-4", "child-4"), mixedGroupName)})
		}},
	}
}

// groupDiffReplay builds the reference render: the script replayed from a fresh
// model, so no cache survives from an earlier step.
func groupDiffReplay(clock *testClock, steps []groupDiffStep, width int) string {
	m := newContentBenchModelWithClock(clock)
	for _, s := range steps {
		m = s.apply(m)
	}
	return m.content.String(width)
}

// TestGroupRenderCacheMatchesFreshReplay compares the incrementally cached
// transcript with a fresh replay after every step (every third step under -race),
// at each listed width. A stale cache entry shows up as a difference at the step
// that should have invalidated it. The narrow width is listed first because it
// wraps each entry over the most rows, which exercises the row split hardest.
func TestGroupRenderCacheMatchesFreshReplay(t *testing.T) {
	t.Parallel()

	clock := newTestClock()
	steps := groupDiffScript()
	// Each replay rebuilds its prefix, so checking every step is quadratic in
	// the step count. The race build checks every third step and the last one.
	stride := 1
	if raceEnabled {
		stride = 3
	}
	for _, width := range raceSample([]int{60, 100}) {
		// One model per width. The settled rows cache is keyed by width, so
		// alternating widths would evict it before each comparison.
		m := newContentBenchModelWithClock(clock)
		for i, step := range steps {
			m = step.apply(m)
			got := m.content.String(width)
			if i%stride != 0 && i != len(steps)-1 {
				continue
			}
			want := groupDiffReplay(clock, steps[:i+1], width)
			if got != want {
				t.Fatalf("step %d %q at width %d: cached transcript differs from fresh replay (got %d bytes, want %d)",
					i, step.name, width, len(got), len(want))
			}
		}
	}
}

// mixedGroupSegment returns the group segment of the transcript.
func mixedGroupSegment(t *testing.T, m *Model) *delegationGroupSegment {
	t.Helper()
	for i := range m.content.segments {
		if g := m.content.segments[i].delegGroupData; g != nil {
			return g
		}
	}
	t.Fatal("no group segment in transcript")
	return nil
}

// TestSpinnerTickReusesSettledRows checks the tick-vs-mutation split: a spinner
// tick re-renders the active card's header but keeps the settled rows cache.
func TestSpinnerTickReusesSettledRows(t *testing.T) {
	t.Parallel()

	m := mixedGroupModelAt(newTestClock(), 2, true, mixedGroupTestMessages())
	m.content.String(80)
	g := mixedGroupSegment(t, m)
	cached := reflect.ValueOf(g.settled.lines).Pointer()
	if cached == 0 {
		t.Fatal("settled rows not cached after the first render")
	}
	m.content.AdvanceDelegationSpinners()
	out := m.content.String(80)
	if got := reflect.ValueOf(g.settled.lines).Pointer(); got != cached {
		t.Errorf("spinner tick replaced the settled rows cache")
	}
	active := g.entries[len(g.entries)-1]
	if want := spinnerFrames[active.spinnerFrame%len(spinnerFrames)]; !strings.Contains(out, want) {
		t.Errorf("active header not re-rendered: spinner frame %q missing after tick", want)
	}
}
