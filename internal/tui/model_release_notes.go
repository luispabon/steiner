package tui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/update"
)

// Release-notes prefs writes are seams so tests can exercise the persistence
// failure paths without a writable cache directory.
var (
	markReleaseNotesShown   = prefs.MarkReleaseNotesShown
	markReleaseNotesFailure = prefs.MarkReleaseNotesFailure
)

// releaseNotesResultMsg carries an asynchronous release-notes fetch result.
// automatic reports whether the fetch came from the startup display rather
// than the /release-notes command, which changes how failures and state are
// handled.
type releaseNotesResultMsg struct {
	notes     update.ReleaseNotes
	err       error
	automatic bool
}

// fetchReleaseNotesCmd starts a release-notes fetch in a tea.Cmd, so neither
// startup nor the composer blocks on GitHub.
func (m *Model) fetchReleaseNotesCmd(automatic bool) tea.Cmd {
	fetch := m.fetchReleaseNotesFunc
	m.releaseNotesFetching = true
	m.releaseNotesInFlightAuto = automatic
	return func() tea.Msg {
		notes, err := fetch()
		return releaseNotesResultMsg{notes: notes, err: err, automatic: automatic}
	}
}

func (m *Model) handleReleaseNotesResultMsg(msg releaseNotesResultMsg) (tea.Model, tea.Cmd) {
	inFlightAuto := m.releaseNotesInFlightAuto
	// A manual /release-notes issued during an automatic fetch adopts that
	// result, so the request is served without a second network call and the
	// display behaves as manual: no seen mark and no backoff.
	promoted := inFlightAuto && m.releaseNotesPromoteManual
	m.releaseNotesFetching = false
	m.releaseNotesInFlightAuto = false
	m.releaseNotesPromoteManual = false
	if !msg.automatic || promoted {
		if m.releaseNotesBusy() {
			// A busy session drops the result with no output at all: the card
			// must not be spliced into a live stream, and a status or error
			// notice would finalize that stream. The user must retry
			// /release-notes once the work finishes.
			return m, nil
		}
		if msg.err != nil {
			m.appendError(msg.err)
			m.syncViewport()
			return m, nil
		}
		m.appendReleaseNotes(msg.notes, false)
		m.syncViewport()
		return m, nil
	}
	if m.releaseNotesSuppressed || m.hideReleaseNotes || m.releaseNotesBusy() {
		// The user already submitted input or turned automatic notes off, or a
		// run started, so drop the result without recording it: a later fresh
		// start may still show this version's notes.
		return m, nil
	}
	if msg.err != nil {
		// Automatic failures stay silent and back off, including a missing
		// release (404).
		if err := markReleaseNotesFailure(m.version, timeNow()); err != nil {
			m.content.AppendNotice(noticeWarn, fmt.Sprintf("release notes state not saved: %v", err), "")
			m.syncViewport()
		}
		return m, nil
	}
	m.appendReleaseNotes(msg.notes, true)
	if m.version != "" {
		if err := markReleaseNotesShown(m.version); err != nil {
			m.content.AppendNotice(noticeWarn, fmt.Sprintf("release notes state not saved: %v", err), "")
		}
	}
	m.syncViewport()
	return m, nil
}

// releaseNotesBusy reports whether a release-notes card must not be shown now.
// It is the /clear busy predicate, so a driver paused on finished sub-agent
// results with nothing still running does not count as busy, plus the
// active-conversation latch for a live stream the driver state has not caught
// up with yet.
func (m *Model) releaseNotesBusy() bool {
	return m.clearBusy() || m.hasActiveConversation()
}

// appendReleaseNotes renders the display-only card in the transcript. The card
// never enters model context or session history.
func (m *Model) appendReleaseNotes(notes update.ReleaseNotes, automatic bool) {
	if m.appendReleaseNotesFn != nil {
		m.appendReleaseNotesFn(notes, automatic)
		return
	}
	m.content.AppendReleaseNotes(notes.Title, notes.Body, notes.URL, notes.BodyTruncated, automatic)
}

// executeShowReleaseNotesAction shows the running version's notes on demand.
// Manual display bypasses the release-notes state and backoff and never
// writes them. The request is refused while any run, tool call, delegation,
// compaction or oneshot owns the session, and the refusal says to retry after
// it finishes: a fetch started mid-run would only be dropped when it lands.
func (m *Model) executeShowReleaseNotesAction() (tea.Model, tea.Cmd) {
	m.input.Reset()
	m.relayoutInput()
	if m.fetchReleaseNotesFunc == nil {
		m.content.AppendLine("status: release notes are available for stable release builds only")
		m.syncViewport()
		return m, nil
	}
	if m.releaseNotesBusy() {
		m.content.AppendLine("status: cannot show release notes while a run is in progress; retry after it finishes")
		m.syncViewport()
		return m, nil
	}
	if m.releaseNotesFetching {
		if !m.releaseNotesInFlightAuto {
			m.content.AppendLine("status: release notes are already being fetched")
			m.syncViewport()
			return m, nil
		}
		// The startup fetch already asked GitHub. Show its result on demand
		// instead of starting a second request; if a run starts before it
		// lands the result is dropped, so the user asks again afterwards.
		m.releaseNotesPromoteManual = true
		m.content.AppendLine("status: release notes will show when the startup fetch finishes; run /release-notes again if a run starts first")
		m.syncViewport()
		return m, nil
	}
	return m, m.fetchReleaseNotesCmd(false)
}

// executeSetReleaseNotesAutoAction saves the automatic-display preference.
// It never fetches: turning notes back on affects the next fresh start only.
func (m *Model) executeSetReleaseNotesAutoAction(value string) (tea.Model, tea.Cmd) {
	m.input.Reset()
	m.relayoutInput()
	hide := value == "off"
	m.hideReleaseNotes = hide
	if err := prefs.SetHideReleaseNotes(hide); err != nil {
		m.content.AppendNotice(noticeWarn, fmt.Sprintf("prefs save failed: %v", err), "")
	}
	if hide {
		m.content.AppendLine("status: release notes will not show automatically at startup")
	} else {
		m.content.AppendLine("status: release notes will show automatically at startup")
	}
	m.syncViewport()
	return m, nil
}

func (m *Model) executeInvalidReleaseNotesArgAction(arg string) (tea.Model, tea.Cmd) {
	m.input.Reset()
	m.relayoutInput()
	m.content.AppendLine(fmt.Sprintf("status: unknown /release-notes argument %q; use on or off", arg))
	m.syncViewport()
	return m, nil
}
