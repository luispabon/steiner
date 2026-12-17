package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/tui/prefs"
	"github.com/luispabon/steiner/internal/update"
)

// releaseNotesCall records one release-notes transcript append.
type releaseNotesCall struct {
	notes     update.ReleaseNotes
	automatic bool
}

// releaseNotesSeams replaces the prefs writers for one test and reports what
// they recorded.
type releaseNotesSeams struct {
	shownVersions   []string
	failureVersions []string
	failures        []time.Time
}

func stubReleaseNotesSeams(t *testing.T, shownErr, failureErr error) *releaseNotesSeams {
	t.Helper()
	s := &releaseNotesSeams{}
	oldShown, oldFailure := markReleaseNotesShown, markReleaseNotesFailure
	markReleaseNotesShown = func(version string) error {
		s.shownVersions = append(s.shownVersions, version)
		return shownErr
	}
	markReleaseNotesFailure = func(version string, now time.Time) error {
		s.failureVersions = append(s.failureVersions, version)
		s.failures = append(s.failures, now)
		return failureErr
	}
	t.Cleanup(func() {
		markReleaseNotesShown, markReleaseNotesFailure = oldShown, oldFailure
	})
	return s
}

func releaseNotesTestModel(t *testing.T, cfg Config) *Model {
	t.Helper()
	m := newModel(cfg, nil)
	return updateModel(t, m, tea.WindowSizeMsg{Width: 80, Height: 10})
}

func captureReleaseNotesAppends(m *Model) *[]releaseNotesCall {
	calls := &[]releaseNotesCall{}
	m.appendReleaseNotesFn = func(notes update.ReleaseNotes, automatic bool) {
		*calls = append(*calls, releaseNotesCall{notes: notes, automatic: automatic})
	}
	return calls
}

func submitInput(t *testing.T, m *Model, value string) *Model {
	t.Helper()
	m.input.SetValue(value)
	return updateModel(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
}

func lastSegmentText(m *Model) string {
	if len(m.content.segments) == 0 {
		return ""
	}
	return stripANSI(m.content.segments[len(m.content.segments)-1].text)
}

func TestParseInputReleaseNotesCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		input       string
		wantShow    bool
		wantAuto    string
		wantInvalid string
		wantSubmit  string
	}{
		{input: "/release-notes", wantShow: true},
		{input: "  /release-notes  ", wantShow: true},
		{input: "/release-notes on", wantAuto: "on"},
		{input: "/release-notes off", wantAuto: "off"},
		{input: "/release-notes sometimes", wantInvalid: "sometimes"},
		{input: "/release-notes on now", wantInvalid: "on now"},
		{input: "/release-notesfoo", wantSubmit: "/release-notesfoo"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()
			action := parseInputWithSkills(tt.input, nil, nil)
			if action.showReleaseNotes != tt.wantShow {
				t.Errorf("showReleaseNotes = %v, want %v", action.showReleaseNotes, tt.wantShow)
			}
			if action.setReleaseNotesAuto != tt.wantAuto {
				t.Errorf("setReleaseNotesAuto = %q, want %q", action.setReleaseNotesAuto, tt.wantAuto)
			}
			if action.invalidReleaseNotesArg != tt.wantInvalid {
				t.Errorf("invalidReleaseNotesArg = %q, want %q", action.invalidReleaseNotesArg, tt.wantInvalid)
			}
			if action.submit != tt.wantSubmit {
				t.Errorf("submit = %q, want %q", action.submit, tt.wantSubmit)
			}
		})
	}
}

func TestReleaseNotesAutomaticResultShownAndRecorded(t *testing.T) {
	seams := stubReleaseNotesSeams(t, nil, nil)
	notes := update.ReleaseNotes{Title: "v1.2.3", Body: "body", URL: "https://example.test/release"}
	m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
		return notes, nil
	}, AutoReleaseNotes: true})
	calls := captureReleaseNotesAppends(m)

	updateModel(t, m, releaseNotesResultMsg{notes: notes, automatic: true})

	if len(*calls) != 1 || !(*calls)[0].automatic || (*calls)[0].notes != notes {
		t.Fatalf("appends = %#v, want one automatic append of the fetched notes", *calls)
	}
	if len(seams.shownVersions) != 1 || seams.shownVersions[0] != "1.2.3" {
		t.Fatalf("shown versions = %#v, want [1.2.3]", seams.shownVersions)
	}
	if len(seams.failures) != 0 {
		t.Fatalf("failures = %#v, want none", seams.failures)
	}
}

func TestReleaseNotesAutomaticResultDropped(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, m *Model) *Model
	}{
		{
			name: "after prompt submit",
			setup: func(t *testing.T, m *Model) *Model {
				return submitInput(t, m, "hello")
			},
		},
		{
			name: "after command submit",
			setup: func(t *testing.T, m *Model) *Model {
				return submitInput(t, m, "/config")
			},
		},
		{
			name: "after hide preference",
			setup: func(_ *testing.T, m *Model) *Model {
				m.hideReleaseNotes = true
				return m
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seams := stubReleaseNotesSeams(t, nil, nil)
			m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
				return update.ReleaseNotes{}, nil
			}, AutoReleaseNotes: true})
			calls := captureReleaseNotesAppends(m)
			m = tt.setup(t, m)
			before := len(m.content.segments)

			m = updateModel(t, m, releaseNotesResultMsg{notes: update.ReleaseNotes{Title: "v1.2.3"}, automatic: true})

			if len(*calls) != 0 {
				t.Fatalf("appends = %#v, want none", *calls)
			}
			if len(seams.shownVersions) != 0 || len(seams.failures) != 0 {
				t.Fatalf("state writes = shown %#v, failures %#v; want none", seams.shownVersions, seams.failures)
			}
			if len(m.content.segments) != before {
				t.Fatalf("transcript grew by %d segments, want none on a dropped result", len(m.content.segments)-before)
			}
		})
	}
}

func TestReleaseNotesAutomaticFailureIsSilentWithBackoff(t *testing.T) {
	seams := stubReleaseNotesSeams(t, nil, nil)
	m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
		return update.ReleaseNotes{}, nil
	}, AutoReleaseNotes: true})
	calls := captureReleaseNotesAppends(m)
	before := len(m.content.segments)

	m = updateModel(t, m, releaseNotesResultMsg{err: errors.New("no release"), automatic: true})

	if len(*calls) != 0 {
		t.Fatalf("appends = %#v, want none", *calls)
	}
	if len(seams.shownVersions) != 0 {
		t.Fatalf("shown versions = %#v, want none", seams.shownVersions)
	}
	if len(seams.failures) != 1 || seams.failures[0].IsZero() {
		t.Fatalf("failures = %#v, want one recorded failure time", seams.failures)
	}
	if len(seams.failureVersions) != 1 || seams.failureVersions[0] != "1.2.3" {
		t.Fatalf("failure versions = %#v, want [1.2.3]", seams.failureVersions)
	}
	if len(m.content.segments) != before {
		t.Fatalf("transcript grew by %d segments, want silent failure", len(m.content.segments)-before)
	}
}

func TestReleaseNotesAutomaticPersistenceFailureReportsStatus(t *testing.T) {
	tests := []struct {
		name      string
		msg       releaseNotesResultMsg
		shownErr  error
		failErr   error
		wantShown int
		wantFails int
	}{
		{
			name:      "failure backoff not saved",
			msg:       releaseNotesResultMsg{err: errors.New("no release"), automatic: true},
			failErr:   errors.New("disk full"),
			wantFails: 1,
		},
		{
			name:      "shown state not saved",
			msg:       releaseNotesResultMsg{automatic: true},
			shownErr:  errors.New("disk full"),
			wantShown: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seams := stubReleaseNotesSeams(t, tt.shownErr, tt.failErr)
			m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
				return update.ReleaseNotes{}, nil
			}, AutoReleaseNotes: true})
			calls := captureReleaseNotesAppends(m)

			m = updateModel(t, m, tt.msg)

			if len(seams.shownVersions) != tt.wantShown || len(seams.failures) != tt.wantFails {
				t.Fatalf("state writes = shown %#v, failures %#v; want %d/%d", seams.shownVersions, seams.failures, tt.wantShown, tt.wantFails)
			}
			if got := lastSegmentText(m); !strings.Contains(got, "release notes state not saved") {
				t.Fatalf("last segment = %q, want persistence failure status", got)
			}
			if tt.msg.err == nil && len(*calls) != 1 {
				t.Fatalf("appends = %#v, want the notes appended before the failed mark", *calls)
			}
		})
	}
}

func TestReleaseNotesManualResult(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		wantError string
	}{
		{name: "success"},
		{name: "failure is reported", err: errors.New("rate limited; set STEINER_GITHUB_TOKEN"), wantError: "STEINER_GITHUB_TOKEN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seams := stubReleaseNotesSeams(t, nil, nil)
			m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
				return update.ReleaseNotes{}, nil
			}})
			calls := captureReleaseNotesAppends(m)
			notes := update.ReleaseNotes{Title: "v1.2.3", Body: "body", URL: "https://example.test/release"}

			m = updateModel(t, m, releaseNotesResultMsg{notes: notes, err: tt.err})

			if tt.err == nil {
				if len(*calls) != 1 || (*calls)[0].automatic || (*calls)[0].notes != notes {
					t.Fatalf("appends = %#v, want one manual append", *calls)
				}
			} else {
				if len(*calls) != 0 {
					t.Fatalf("appends = %#v, want none on failure", *calls)
				}
				if got := lastSegmentText(m); !strings.Contains(got, tt.wantError) {
					t.Fatalf("last segment = %q, want the fetch error", got)
				}
			}
			if len(seams.shownVersions) != 0 || len(seams.failures) != 0 {
				t.Fatalf("manual display wrote state: shown %#v, failures %#v", seams.shownVersions, seams.failures)
			}
		})
	}
}

func TestReleaseNotesCommandUnavailableOnDevBuild(t *testing.T) {
	m := releaseNotesTestModel(t, Config{Version: "dev"})

	m = submitInput(t, m, "/release-notes")

	if m.releaseNotesFetching {
		t.Fatal("release-notes fetch started on a dev build")
	}
	if got := lastSegmentText(m); !strings.Contains(got, "stable release builds only") {
		t.Fatalf("last segment = %q, want the build-availability status", got)
	}
}

func TestReleaseNotesCommandRefusedWhileBusy(t *testing.T) {
	tests := []struct {
		name string
		busy func(*Model)
	}{
		{"streaming run", func(m *Model) { m.status.mode = "running" }},
		{"compaction", func(m *Model) { m.compaction = compactionState{active: true} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fetches := 0
			m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
				fetches++
				return update.ReleaseNotes{}, nil
			}})
			tt.busy(m)
			m.input.SetValue("/release-notes")

			// The key path steers input during a run, so exercise the command
			// entry point directly: the command must still refuse while busy.
			next, _ := m.handleEnter()
			m = next.(*Model)

			if m.releaseNotesFetching || fetches != 0 {
				t.Fatalf("fetch started while busy: fetching=%v fetches=%d", m.releaseNotesFetching, fetches)
			}
			if got := lastSegmentText(m); !strings.Contains(got, "retry after it finishes") {
				t.Fatalf("last segment = %q, want a retry-after-run busy status", got)
			}
		})
	}
}

func TestReleaseNotesCommandDeduplicatesInflight(t *testing.T) {
	m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
		return update.ReleaseNotes{}, nil
	}})

	m = submitInput(t, m, "/release-notes")
	if !m.releaseNotesFetching {
		t.Fatal("first /release-notes did not start a fetch")
	}
	m = submitInput(t, m, "/release-notes")

	if got := lastSegmentText(m); !strings.Contains(got, "already being fetched") {
		t.Fatalf("last segment = %q, want a duplicate-request status", got)
	}
	if !m.releaseNotesFetching {
		t.Fatal("duplicate request cleared the in-flight flag")
	}
}

func TestReleaseNotesManualDuringAutomaticFetchPromotesResult(t *testing.T) {
	seams := stubReleaseNotesSeams(t, nil, nil)
	notes := update.ReleaseNotes{Title: "v1.2.3", Body: "body", URL: "https://example.test/release"}
	m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
		return notes, nil
	}, AutoReleaseNotes: true})
	calls := captureReleaseNotesAppends(m)
	m.Init() // starts the automatic fetch
	if !m.releaseNotesFetching || !m.releaseNotesInFlightAuto {
		t.Fatalf("startup fetch not armed: fetching=%v automatic=%v", m.releaseNotesFetching, m.releaseNotesInFlightAuto)
	}

	m = submitInput(t, m, "/release-notes")

	if !m.releaseNotesFetching || !m.releaseNotesInFlightAuto {
		t.Fatalf("manual request restarted the fetch: fetching=%v automatic=%v", m.releaseNotesFetching, m.releaseNotesInFlightAuto)
	}
	if !m.releaseNotesPromoteManual {
		t.Fatal("manual request did not adopt the in-flight automatic fetch")
	}
	if got := lastSegmentText(m); !strings.Contains(got, "run /release-notes again") {
		t.Fatalf("last segment = %q, want a status naming the retry", got)
	}

	updateModel(t, m, releaseNotesResultMsg{notes: notes, automatic: true})

	if len(*calls) != 1 || (*calls)[0].automatic || (*calls)[0].notes != notes {
		t.Fatalf("appends = %#v, want one manual append of the promoted result", *calls)
	}
	if len(seams.shownVersions) != 0 || len(seams.failures) != 0 {
		t.Fatalf("promoted display wrote state: shown %#v, failures %#v", seams.shownVersions, seams.failures)
	}
}

func TestReleaseNotesManualDuringAutomaticFetchReportsPromotedFailure(t *testing.T) {
	seams := stubReleaseNotesSeams(t, nil, nil)
	m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
		return update.ReleaseNotes{}, nil
	}, AutoReleaseNotes: true})
	calls := captureReleaseNotesAppends(m)
	m.Init()
	m = submitInput(t, m, "/release-notes")

	m = updateModel(t, m, releaseNotesResultMsg{err: errors.New("rate limited; set STEINER_GITHUB_TOKEN"), automatic: true})

	if len(*calls) != 0 {
		t.Fatalf("appends = %#v, want none on failure", *calls)
	}
	if len(seams.failures) != 0 {
		t.Fatalf("failures = %#v, want none: a promoted manual failure does not back off", seams.failures)
	}
	if got := lastSegmentText(m); !strings.Contains(got, "STEINER_GITHUB_TOKEN") {
		t.Fatalf("last segment = %q, want the informative fetch error", got)
	}
}

func TestReleaseNotesAutomaticResultDroppedWhileRunning(t *testing.T) {
	tests := []struct {
		name string
		msg  releaseNotesResultMsg
		busy func(*Model)
	}{
		{
			name: "success while streaming",
			msg:  releaseNotesResultMsg{notes: update.ReleaseNotes{Title: "v1.2.3"}, automatic: true},
			busy: func(m *Model) { m.status.mode = "running" },
		},
		{
			name: "failure while streaming",
			msg:  releaseNotesResultMsg{err: errors.New("no release"), automatic: true},
			busy: func(m *Model) { m.status.mode = "running" },
		},
		{
			name: "success during oneshot",
			msg:  releaseNotesResultMsg{notes: update.ReleaseNotes{Title: "v1.2.3"}, automatic: true},
			busy: func(m *Model) { m.oneshotRunning = true },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seams := stubReleaseNotesSeams(t, nil, nil)
			m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
				return update.ReleaseNotes{}, nil
			}, AutoReleaseNotes: true})
			calls := captureReleaseNotesAppends(m)
			tt.busy(m)
			before := len(m.content.segments)

			m = updateModel(t, m, tt.msg)

			if len(*calls) != 0 {
				t.Fatalf("appends = %#v, want none while a run is active", *calls)
			}
			if len(seams.shownVersions) != 0 || len(seams.failures) != 0 {
				t.Fatalf("state writes = shown %#v, failures %#v; want none", seams.shownVersions, seams.failures)
			}
			if len(m.content.segments) != before {
				t.Fatalf("transcript grew by %d segments, want a silent drop", len(m.content.segments)-before)
			}
			if m.releaseNotesFetching || m.releaseNotesInFlightAuto {
				t.Fatalf("in-flight state not cleared: fetching=%v automatic=%v", m.releaseNotesFetching, m.releaseNotesInFlightAuto)
			}
		})
	}
}

// releaseNotesStreamSnapshot captures the live stream state a busy result must
// not disturb. Every field is comparable, so snapshots compare with ==.
type releaseNotesStreamSnapshot struct {
	streaming bool
	phase     string
	source    output.ChunkSource
	buffer    string
	hadChunks bool
	segments  int
}

func snapshotReleaseNotesStream(m *Model) releaseNotesStreamSnapshot {
	return releaseNotesStreamSnapshot{
		streaming: m.content.streaming,
		phase:     m.content.streamingPhase,
		source:    m.content.streamingSource,
		buffer:    m.content.streamBuffer,
		hadChunks: m.content.hadChunks,
		segments:  len(m.content.segments),
	}
}

func TestReleaseNotesBusyResultsLeaveStreamUntouched(t *testing.T) {
	tests := []struct {
		name         string
		msgAutomatic bool
		err          error
		stream       bool
		busy         func(*Model)
	}{
		{
			name:         "promoted success while streaming",
			msgAutomatic: true,
			stream:       true,
		},
		{
			name:         "promoted failure while streaming",
			msgAutomatic: true,
			err:          errors.New("no release for this version"),
			stream:       true,
		},
		{
			name:   "manual success while streaming",
			stream: true,
		},
		{
			name:   "manual failure while streaming",
			err:    errors.New("rate limited; set STEINER_GITHUB_TOKEN"),
			stream: true,
		},
		{
			name: "manual success during oneshot",
			busy: func(m *Model) { m.oneshotRunning = true },
		},
		{
			name: "manual success during compaction",
			busy: func(m *Model) { m.compaction = compactionState{active: true} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			seams := stubReleaseNotesSeams(t, nil, nil)
			m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
				return update.ReleaseNotes{}, nil
			}, AutoReleaseNotes: tt.msgAutomatic})
			calls := captureReleaseNotesAppends(m)
			if tt.msgAutomatic {
				m.Init()
			}
			m = submitInput(t, m, "/release-notes")
			if !m.releaseNotesFetching {
				t.Fatal("/release-notes did not leave a fetch in flight")
			}
			if tt.busy != nil {
				tt.busy(m)
			}
			if tt.stream {
				m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantChunkEventWithSource(1, "partial answer", output.ChunkSourceAssistant)})
				if !m.content.streaming || m.content.streamingPhase == "" {
					t.Fatalf("stream not live before the result: streaming=%v phase=%q", m.content.streaming, m.content.streamingPhase)
				}
			}
			before := snapshotReleaseNotesStream(m)

			m = updateModel(t, m, releaseNotesResultMsg{
				notes:     update.ReleaseNotes{Title: "v1.2.3", Body: "body", URL: "https://example.test/release"},
				err:       tt.err,
				automatic: tt.msgAutomatic,
			})

			after := snapshotReleaseNotesStream(m)
			if after != before {
				t.Fatalf("busy result changed the stream: before %+v, after %+v", before, after)
			}
			if len(after.buffer) == 0 && tt.stream {
				t.Fatal("stream buffer empty after a busy result, want the partial answer intact")
			}
			if len(*calls) != 0 {
				t.Fatalf("appends = %#v, want none while busy", *calls)
			}
			if len(seams.shownVersions) != 0 || len(seams.failures) != 0 {
				t.Fatalf("state writes = shown %#v, failures %#v; want none", seams.shownVersions, seams.failures)
			}
			if m.releaseNotesFetching || m.releaseNotesInFlightAuto || m.releaseNotesPromoteManual {
				t.Fatalf("in-flight state not cleared: fetching=%v automatic=%v promote=%v",
					m.releaseNotesFetching, m.releaseNotesInFlightAuto, m.releaseNotesPromoteManual)
			}
		})
	}
}

func TestReleaseNotesHeldWaitingExemption(t *testing.T) {
	heldWaiting := func(m *Model) {
		m.convStateSeen = true
		m.convState = output.ConversationStateEvent{State: conversationStateWaiting, Held: true, Pending: 2}
	}
	notes := update.ReleaseNotes{Title: "v1.2.3", Body: "body", URL: "https://example.test/release"}

	t.Run("finished results with nothing running are not busy", func(t *testing.T) {
		seams := stubReleaseNotesSeams(t, nil, nil)
		m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
			return notes, nil
		}, AutoReleaseNotes: true})
		calls := captureReleaseNotesAppends(m)
		heldWaiting(m)

		if m.releaseNotesBusy() {
			t.Fatal("held waiting state without delegations counted as busy")
		}

		m = updateModel(t, m, releaseNotesResultMsg{notes: notes, automatic: true})
		if len(*calls) != 1 || !(*calls)[0].automatic {
			t.Fatalf("appends = %#v, want the automatic card", *calls)
		}
		if len(seams.shownVersions) != 1 || seams.shownVersions[0] != "1.2.3" {
			t.Fatalf("shown versions = %#v, want [1.2.3]", seams.shownVersions)
		}

		updateModel(t, m, releaseNotesResultMsg{notes: notes})
		if len(*calls) != 2 || (*calls)[1].automatic {
			t.Fatalf("appends = %#v, want a second manual card", *calls)
		}
	})

	t.Run("a live stream still blocks", func(t *testing.T) {
		seams := stubReleaseNotesSeams(t, nil, nil)
		m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
			return notes, nil
		}, AutoReleaseNotes: true})
		calls := captureReleaseNotesAppends(m)
		heldWaiting(m)
		m = updateModel(t, m, runtimeEventMsg{Event: output.NewAssistantChunkEventWithSource(1, "partial answer", output.ChunkSourceAssistant)})

		if !m.releaseNotesBusy() {
			t.Fatal("held waiting state with a live stream did not count as busy")
		}
		before := snapshotReleaseNotesStream(m)
		m = updateModel(t, m, releaseNotesResultMsg{notes: notes})
		after := snapshotReleaseNotesStream(m)

		if after != before {
			t.Fatalf("busy result changed the stream: before %+v, after %+v", before, after)
		}
		if len(*calls) != 0 {
			t.Fatalf("appends = %#v, want none while a stream is live", *calls)
		}
		if len(seams.shownVersions) != 0 || len(seams.failures) != 0 {
			t.Fatalf("state writes = shown %#v, failures %#v; want none", seams.shownVersions, seams.failures)
		}
	})
}

func TestReleaseNotesTogglePreference(t *testing.T) {
	// os.UserHomeDir reads USERPROFILE on Windows, so both are redirected to
	// keep the prefs write out of the real profile.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
		return update.ReleaseNotes{}, nil
	}})

	m = submitInput(t, m, "/release-notes off")

	if !m.hideReleaseNotes {
		t.Fatal("model did not record the hide preference")
	}
	if m.releaseNotesFetching {
		t.Fatal("/release-notes off started a fetch")
	}
	p, err := prefs.Load()
	if err != nil {
		t.Fatalf("prefs.Load() = %v", err)
	}
	if !p.HideReleaseNotes {
		t.Fatal("hide_release_notes was not persisted")
	}

	m = submitInput(t, m, "/release-notes on")

	if m.hideReleaseNotes {
		t.Fatal("model did not clear the hide preference")
	}
	p, err = prefs.Load()
	if err != nil {
		t.Fatalf("prefs.Load() = %v", err)
	}
	if p.HideReleaseNotes {
		t.Fatal("hide_release_notes was not cleared")
	}
}

func TestReleaseNotesInvalidArgumentReportsUsage(t *testing.T) {
	m := releaseNotesTestModel(t, Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
		return update.ReleaseNotes{}, nil
	}})

	m = submitInput(t, m, "/release-notes sometimes")

	if m.releaseNotesFetching {
		t.Fatal("invalid argument started a fetch")
	}
	if got := lastSegmentText(m); !strings.Contains(got, "use on or off") {
		t.Fatalf("last segment = %q, want the usage status", got)
	}
}

func TestReleaseNotesAutomaticFetchOnlyWhenConfigured(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
		want bool
	}{
		{name: "automatic on", cfg: Config{Version: "1.2.3", AutoReleaseNotes: true, FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
			return update.ReleaseNotes{}, nil
		}}, want: true},
		{name: "automatic off", cfg: Config{Version: "1.2.3", FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
			return update.ReleaseNotes{}, nil
		}}},
		{name: "no fetcher", cfg: Config{Version: "dev", AutoReleaseNotes: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := newModel(tt.cfg, nil)
			m.Init()
			if m.releaseNotesFetching != tt.want {
				t.Fatalf("releaseNotesFetching = %v, want %v", m.releaseNotesFetching, tt.want)
			}
		})
	}
}

func TestReleaseNotesFetchCmdReturnsTaggedResult(t *testing.T) {
	notes := update.ReleaseNotes{Title: "v1.2.3", Body: "body", URL: "link"}
	m := newModel(Config{FetchReleaseNotesFunc: func() (update.ReleaseNotes, error) {
		return notes, nil
	}}, nil)

	msg, ok := m.fetchReleaseNotesCmd(true)().(releaseNotesResultMsg)
	if !ok {
		t.Fatalf("fetch cmd returned %T, want releaseNotesResultMsg", msg)
	}
	if !msg.automatic || msg.err != nil || msg.notes != notes {
		t.Fatalf("result = %#v, want automatic success with the fetched notes", msg)
	}
}
