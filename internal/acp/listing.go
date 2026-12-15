package acp

import (
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/session"
)

const (
	// sessionListPageSize bounds one cursor-paged session list response.
	sessionListPageSize = 50
	// sessionListCursorPrefix versions the decoded cursor payload so tokens
	// from a future format are rejected instead of misread as offsets.
	sessionListCursorPrefix = "v1:"
)

// errInvalidCursor reports a session list cursor that is malformed or points
// past the end of the grouped session list.
var errInvalidCursor = errors.New("invalid session list cursor")

// listStoredSessions builds the ACP session list for one canonical project
// root. Entries without a matching ProjectRoot are excluded. Each thread is
// listed once under its thread ID (ThreadID, or ID for legacy records), the
// session ID that session/new returned and session/load accepts; its title and
// UpdatedAt come from the thread's most recently updated record. Results are
// newest-first, with thread ID ascending as the deterministic tie-break. With an
// empty cursor the full list is returned; otherwise the
// cursor is decoded as a zero-based offset into the grouped list and at most
// sessionListPageSize entries are returned, with NextCursor set only when more
// entries remain. A valid cursor for offset zero selects the first page.
func listStoredSessions(store *session.Store, cwd, cursor string) (sdk.ListSessionsResponse, error) {
	if store == nil {
		return sdk.ListSessionsResponse{}, errors.New("list sessions: nil store")
	}
	entries, err := store.List()
	if err != nil {
		return sdk.ListSessionsResponse{}, fmt.Errorf("list sessions: %w", err)
	}

	grouped := groupSessionsByThread(entries, cwd)
	offset := 0
	limit := len(grouped)
	if cursor != "" {
		offset, err = decodeSessionListCursor(cursor)
		if err != nil {
			return sdk.ListSessionsResponse{}, err
		}
		if offset > len(grouped) {
			return sdk.ListSessionsResponse{}, fmt.Errorf("%w: offset %d past %d sessions", errInvalidCursor, offset, len(grouped))
		}
		if limit > sessionListPageSize {
			limit = sessionListPageSize
		}
	}

	end := min(offset+limit, len(grouped))
	page := grouped[offset:end]
	resp := sdk.ListSessionsResponse{
		Sessions: make([]sdk.SessionInfo, 0, len(page)),
	}
	for _, entry := range page {
		resp.Sessions = append(resp.Sessions, sdk.SessionInfo{
			SessionId: sdk.SessionId(sessionThreadID(entry)),
			Cwd:       cwd,
			Title:     sdk.Ptr(entry.Title),
			UpdatedAt: sdk.Ptr(entry.UpdatedAt.UTC().Format(time.RFC3339Nano)),
		})
	}
	if cursor != "" && end < len(grouped) {
		resp.NextCursor = sdk.Ptr(encodeSessionListCursor(end))
	}
	return resp, nil
}

// groupSessionsByThread filters entries to cwd and keeps the newest record per
// thread, sorted newest-first with thread ID ascending as the tie-break.
func groupSessionsByThread(entries []session.IndexEntry, cwd string) []session.IndexEntry {
	byThread := make(map[string]session.IndexEntry)
	for _, entry := range entries {
		if entry.ProjectRoot == "" || entry.ProjectRoot != cwd {
			continue
		}
		threadID := sessionThreadID(entry)
		best, ok := byThread[threadID]
		if !ok || newerSessionEntry(entry, best) {
			byThread[threadID] = entry
		}
	}

	grouped := make([]session.IndexEntry, 0, len(byThread))
	for _, entry := range byThread {
		grouped = append(grouped, entry)
	}
	sort.Slice(grouped, func(i, j int) bool {
		if !grouped[i].UpdatedAt.Equal(grouped[j].UpdatedAt) {
			return grouped[i].UpdatedAt.After(grouped[j].UpdatedAt)
		}
		return sessionThreadID(grouped[i]) < sessionThreadID(grouped[j])
	})
	return grouped
}

// sessionThreadID returns the ACP session ID for entry: its thread ID, or its own
// ID for a legacy record written before ThreadID existed. resolveLoadSession
// applies the same rule.
func sessionThreadID(entry session.IndexEntry) string {
	if entry.ThreadID != "" {
		return entry.ThreadID
	}
	return entry.ID
}

// newerSessionEntry reports whether a sorts before b: later UpdatedAt first,
// then lexicographically smaller ID.
func newerSessionEntry(a, b session.IndexEntry) bool {
	if !a.UpdatedAt.Equal(b.UpdatedAt) {
		return a.UpdatedAt.After(b.UpdatedAt)
	}
	return a.ID < b.ID
}

func encodeSessionListCursor(offset int) string {
	payload := sessionListCursorPrefix + strconv.Itoa(offset)
	return base64.RawURLEncoding.EncodeToString([]byte(payload))
}

func decodeSessionListCursor(cursor string) (int, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, fmt.Errorf("%w: malformed", errInvalidCursor)
	}
	rest, ok := strings.CutPrefix(string(raw), sessionListCursorPrefix)
	if !ok || rest == "" {
		return 0, fmt.Errorf("%w: malformed", errInvalidCursor)
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("%w: malformed", errInvalidCursor)
		}
	}
	offset, err := strconv.Atoi(rest)
	if err != nil {
		return 0, fmt.Errorf("%w: malformed", errInvalidCursor)
	}
	return offset, nil
}
