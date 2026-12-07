package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/output"
)

func TestToolCallGroupEntryAtRowWrapsLongOutput(t *testing.T) {
	tests := []struct {
		name   string
		result func() string
	}{
		{name: "long line", result: func() string { return strings.Repeat("x", 300) }},
		{name: "tab", result: func() string { return "before\t" + strings.Repeat("y", 80) }},
		{name: "CRLF", result: func() string { return strings.Repeat("a", 60) + "\r\n" + strings.Repeat("b", 60) }},
		{name: "multiple expanded entries", result: func() string { return strings.Repeat("z", 160) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newGroupedToolTestModel(t)
			group := m.content.segments[0].toolGroupData
			group.entries[0].collapsed = false
			group.entries[0].body = tt.result()
			if tt.name == "multiple expanded entries" {
				group.entries[1].collapsed = false
				group.entries[1].body = strings.Repeat("q", 140)
			}
			m.content.gen++
			m.syncViewport()
			assertRenderedGroupRowMapping(t, m, group)
		})
	}
}

func TestModelMouseClickSecondGroupedEntryAfterLongOutput(t *testing.T) {
	m := newGroupedToolTestModel(t)
	group := m.content.segments[0].toolGroupData
	group.entries[0].collapsed = false
	group.entries[0].body = strings.Repeat("x", 300)
	m.content.gen++
	m.syncViewport()

	top, ok := m.content.toolCallGroupEntryTopRow(group, 1, m.contentRenderWidth())
	if !ok {
		t.Fatal("second entry top row not found")
	}
	l, _ := m.regionXBounds(regionViewport)
	y := m.screenYAtContentLine(top)
	m.lastClickTime = m.lastClickTime.Add(-600 * time.Millisecond)
	m = updateModel(t, m, mouseClickMsg{x: l + 5, y: y})
	m = updateModel(t, m, mouseReleaseMsg{x: l + 5, y: y})
	if group.entries[0].collapsed {
		t.Fatal("first grouped entry changed after second entry click")
	}
	if group.entries[1].collapsed {
		t.Fatal("second grouped entry did not expand")
	}
}

func newGroupedToolTestModel(t *testing.T) *Model {
	t.Helper()
	m := newModel(Config{}, nil)
	m = updateModel(t, m, tea.WindowSizeMsg{Width: 100, Height: 35})
	for i := 0; i < 3; i++ {
		id := fmt.Sprintf("call_%d", i)
		m = updateModel(t, m, runtimeEventMsg{Event: output.NewToolCallStartedEvent(1, "bash", id, map[string]any{"command": fmt.Sprintf("echo entry %d", i)})})
		m = updateModel(t, m, runtimeEventMsg{Event: output.NewToolCallFinishedEvent(1, "bash", id, strings.Repeat("result", 2), nil)})
	}
	return m
}

func assertRenderedGroupRowMapping(t *testing.T, m *Model, group *toolCallGroupSegment) {
	t.Helper()
	const marker = "entry"
	headerRow := make([]int, len(group.entries))
	for i := range group.entries {
		headerRow[i] = -1
		for line, rendered := range m.bgFormat.lines {
			if strings.Contains(stripANSI(rendered), fmt.Sprintf("echo %s %d", marker, i)) {
				headerRow[i] = line
				break
			}
		}
		if headerRow[i] < 0 {
			t.Fatalf("entry %d header not found in rendered lines", i)
		}
	}
	segmentIndex := -1
	for i := range m.content.segments {
		if m.content.segments[i].toolGroupData == group {
			segmentIndex = i
			break
		}
	}
	if segmentIndex < 0 {
		t.Fatal("group segment not found")
	}
	base, ok := m.content.contentLineForSegmentRow(segmentIndex, 0)
	if !ok {
		t.Fatal("group segment start not found")
	}
	for i, line := range headerRow {
		top, ok := m.content.toolCallGroupEntryTopRow(group, i, m.contentRenderWidth())
		if !ok || line-base != top {
			t.Fatalf("entry %d rendered header row %d, top row %d, segment base %d", i, line, top, base)
		}
	}
	for row := 0; row < m.content.segmentHeight(segmentIndex); row++ {
		mapped := m.content.toolCallGroupEntryAtRow(group, row, m.contentRenderWidth())
		contentLine, ok := m.content.contentLineForSegmentRow(segmentIndex, row)
		if !ok {
			t.Fatalf("segment row %d not found", row)
		}
		want := -1
		for i, line := range headerRow {
			start := line - base
			end := m.content.segmentHeight(segmentIndex) - 2
			if i+1 < len(headerRow) {
				end = headerRow[i+1] - base - 2
			}
			if row >= start && row <= end {
				want = i
			}
		}
		if mapped != want {
			t.Fatalf("rendered segment row %d at content line %d: mapped %d, want %d", row, contentLine, mapped, want)
		}
	}
	for i := range group.entries {
		top, ok := m.content.toolCallGroupEntryTopRow(group, i, m.contentRenderWidth())
		if !ok || m.content.toolCallGroupEntryAtRow(group, top, m.contentRenderWidth()) != i {
			t.Fatalf("entry %d top row %d does not map to entry", i, top)
		}
	}
}
