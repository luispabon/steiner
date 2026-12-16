package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/fsatomic"
)

const (
	indexFile = "index.json"
	// indexLockFile serialises the index read-modify-write across processes.
	// It is a stable sibling of index.json because the index itself is
	// replaced by rename.
	indexLockFile = indexFile + ".lock"

	maxSessions = 25
	sessionExt  = ".json"
	historyFile = "history.md"

	// Transcripts may contain sensitive prompts and tool output.
	dirMode  os.FileMode = 0o700
	fileMode os.FileMode = 0o600
)

// chmod is os.Chmod, swappable so tests can simulate ownership failures.
var chmod = os.Chmod

// fchmod is (*os.File).Chmod, swappable so tests can simulate ownership failures on open archives.
var fchmod = (*os.File).Chmod

// removeAll is os.RemoveAll, swappable so tests can simulate history removal failures.
var removeAll = os.RemoveAll

// secureExistingFiles tightens permissions on session and index files
// created by older versions with world-readable modes. It is best-effort:
// files we cannot chmod (root-owned after a sudo run, root-squash mounts) are
// logged and skipped so the store still opens; new writes use fileMode anyway.
func secureExistingFiles(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("session store: cannot list directory to tighten permissions", "dir", dir, "error", err)
		return
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || (filepath.Ext(name) != sessionExt && !strings.HasSuffix(name, sessionExt+".tmp")) {
			continue
		}
		if err := chmod(filepath.Join(dir, name), fileMode); err != nil && !os.IsNotExist(err) {
			slog.Warn("session store: cannot tighten file permissions", "file", name, "error", err)
		}
	}
}

// Store manages session persistence to disk with atomic writes and eviction.
// Index updates are serialised across processes by the sibling index lock, so
// separate stores pointed at the same directory observe each other's changes.
type Store struct {
	dir   string
	mu    sync.Mutex
	index []IndexEntry
}

// NewStore creates a store for the given directory, creating it if absent.
//
// Opening the store takes the index lock by opening index.json.lock read-write
// and creating it with 0600 when missing. The directory must therefore be
// writable while the file is absent, and an existing lock file must be writable
// by the current user. A read-only directory or lock file that earlier versions
// could open now fails with an index lock error: ordinary lock errors are
// reported rather than skipped. Load, which only reads a session file, does not
// take the index lock.
func NewStore(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, fmt.Errorf("create store directory: %w", err)
	}
	if err := chmod(dir, dirMode); err != nil {
		slog.Warn("session store: cannot tighten directory permissions", "dir", dir, "error", err)
	}
	secureExistingFiles(dir)
	store := &Store{dir: dir}
	lock, err := store.acquireIndex(context.Background())
	if err != nil {
		return nil, err
	}
	store.releaseIndex(lock)
	return store, nil
}

// sessionTempPrefix starts every temporary file fsatomic creates, and the names
// it sweeps as stale orphans. A session file whose name begins with it can be
// removed by another write's sweep.
const sessionTempPrefix = ".tmp-"

// reservedSessionNames are store file names a session id must not reuse. An id
// maps to dir/<id> as its history directory and dir/<id>.json as its session
// file, so the names below would collide with the index file or its lock.
var reservedSessionNames = []string{
	strings.TrimSuffix(indexFile, sessionExt),
	indexFile,
	indexLockFile,
}

// reservedSessionID reports whether id collides with a store file or with
// fsatomic's temporary file naming. Reserved names are compared with EqualFold,
// and trailing dots and spaces are ignored as well because Windows strips them
// from file and directory names.
func reservedSessionID(id string) bool {
	if strings.HasPrefix(strings.ToLower(id), sessionTempPrefix) {
		return true
	}
	trimmed := strings.TrimRight(id, ". ")
	for _, name := range reservedSessionNames {
		if strings.EqualFold(trimmed, name) {
			return true
		}
	}
	return false
}

func safeSessionPath(dir, id string) (string, error) {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id || strings.ContainsAny(id, `/\`) {
		return "", fmt.Errorf("invalid session id %q", id)
	}
	if reservedSessionID(id) {
		return "", fmt.Errorf("reserved session id %q", id)
	}
	return filepath.Join(dir, id+sessionExt), nil
}

// safeSessionDir returns the per-session directory that holds the session's
// history archive. It applies the same id validation as safeSessionPath,
// including the reserved index and index lock file names and the temporary file
// prefix.
func safeSessionDir(dir, id string) (string, error) {
	if _, err := safeSessionPath(dir, id); err != nil {
		return "", err
	}
	return filepath.Join(dir, id), nil
}

// Save writes a session to disk atomically and updates the index.
func (s *Store) Save(session Session) error {
	return s.save(session, nil)
}

// SaveFork writes a forked session to disk atomically and updates the index
// like Save, but eviction never removes parentID or the session being saved.
// When the store holds more than maxSessions entries, the next-oldest eligible
// session is evicted instead. An empty or unknown parentID makes SaveFork
// behave exactly like Save.
func (s *Store) SaveFork(forked Session, parentID string) error {
	protectedIDs := []string{forked.ID}
	if parentID != "" {
		protectedIDs = append(protectedIDs, parentID)
	}
	return s.save(forked, protectedIDs)
}

// save is the shared body of Save and SaveFork. Sessions whose IDs appear in
// protectedIDs are never evicted.
func (s *Store) save(session Session, protectedIDs []string) error {
	lock, err := s.acquireIndex(context.Background())
	if err != nil {
		return err
	}
	defer s.releaseIndex(lock)

	sessionPath, err := safeSessionPath(s.dir, session.ID)
	if err != nil {
		return fmt.Errorf("validate session id: %w", err)
	}
	// Never persist image payloads: strip them from a clone so the caller's
	// lineage is left untouched.
	session.Lineage = agent.LineageWithoutImageData(session.Lineage)
	if err := s.writeAtomic(sessionPath, session); err != nil {
		return fmt.Errorf("write session: %w", err)
	}

	if err := s.updateIndexLocked(session); err != nil {
		return fmt.Errorf("update index: %w", err)
	}

	if err := s.evictOldestLocked(protectedIDs); err != nil {
		return fmt.Errorf("evict oldest: %w", err)
	}

	return nil
}

// SetTitle updates an existing session title under the index lock. It replaces the
// record and index separately, preserving their serialized read-modify-write order.
func (s *Store) SetTitle(id, title string) error {
	if strings.TrimSpace(title) == "" {
		return errors.New("set session title: title is empty")
	}
	lock, err := s.acquireIndex(context.Background())
	if err != nil {
		return err
	}
	defer s.releaseIndex(lock)

	sessionPath, err := safeSessionPath(s.dir, id)
	if err != nil {
		return fmt.Errorf("validate session id: %w", err)
	}
	record, err := s.readSessionPath(sessionPath)
	if err != nil {
		return err
	}
	record = record.WithTitle(title)
	if err := s.writeAtomic(sessionPath, record); err != nil {
		return fmt.Errorf("write session: %w", err)
	}
	if err := s.updateIndexLocked(record); err != nil {
		return fmt.Errorf("update index: %w", err)
	}
	return nil
}

// Load reads a session by ID from disk.
func (s *Store) Load(id string) (Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sessionPath, err := safeSessionPath(s.dir, id)
	if err != nil {
		return Session{}, fmt.Errorf("validate session id: %w", err)
	}
	return s.readSessionPath(sessionPath)
}

func (s *Store) readSessionPath(sessionPath string) (Session, error) {
	data, err := os.ReadFile(sessionPath)
	if err != nil {
		return Session{}, fmt.Errorf("read session: %w", err)
	}

	var session Session
	if err := json.Unmarshal(data, &session); err != nil {
		return Session{}, fmt.Errorf("unmarshal session: %w", err)
	}
	if session.Lineage.Empty() {
		session = restoreLegacyLineage(session, data)
	}

	return session, nil
}

type legacySessionEnvelope struct {
	Conversation []agent.Message `json:"conversation"`
	Messages     []agent.Message `json:"messages"`
}

func restoreLegacyLineage(session Session, data []byte) Session {
	// TODO(legacy-cleanup): remove once legacy session files created before 2026-06-19
	// are no longer supported.
	var legacy legacySessionEnvelope
	if err := json.Unmarshal(data, &legacy); err != nil {
		slog.Warn("session store: cannot decode legacy conversation, keeping session without restored lineage", "session_id", session.ID, "error", err)
		return session
	}

	messages := legacy.Conversation
	if len(messages) == 0 {
		messages = legacy.Messages
	}
	if len(messages) == 0 {
		return session
	}

	session.Lineage = agent.ConversationLineage{
		Generations: []agent.ConversationGeneration{
			{
				ID:       1,
				Messages: messages,
			},
		},
		NextGenerationID: 2,
	}
	return session
}

// List returns all sessions sorted newest-first. It reloads the index from disk
// under the index lock, so entries written by another store process are visible
// and listing needs the same writable directory or lock file as NewStore.
func (s *Store) List() ([]IndexEntry, error) {
	lock, err := s.acquireIndex(context.Background())
	if err != nil {
		return nil, err
	}
	defer s.releaseIndex(lock)

	out := make([]IndexEntry, len(s.index))
	copy(out, s.index)
	return out, nil
}

// Delete removes a session file and its index entry.
func (s *Store) Delete(id string) error {
	sessionPath, err := safeSessionPath(s.dir, id)
	if err != nil {
		return fmt.Errorf("validate session id: %w", err)
	}
	sessionDir, err := safeSessionDir(s.dir, id)
	if err != nil {
		return fmt.Errorf("validate session id: %w", err)
	}

	lock, err := s.acquireIndex(context.Background())
	if err != nil {
		return err
	}
	defer s.releaseIndex(lock)

	if err := os.Remove(sessionPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete session file: %w", err)
	}

	return s.finishRemovalLocked(id, sessionDir)
}

// DeleteThread removes every session record belonging to threadID and returns
// how many records it removed. A record belongs to threadID when its ThreadID
// matches, or, for records written before ThreadID existed, when its own ID
// matches. An empty threadID is invalid: it removes nothing and returns an
// error. All records are removed in one locked pass, so the index is saved once
// and never lists a removed file.
func (s *Store) DeleteThread(threadID string) (int, error) {
	if threadID == "" {
		return 0, errors.New("validate thread id: empty thread id")
	}
	lock, err := s.acquireIndex(context.Background())
	if err != nil {
		return 0, err
	}
	defer s.releaseIndex(lock)

	// Clone so dropping index entries cannot shift the range being iterated.
	entries := slices.Clone(s.index)
	var (
		removed int
		errs    []error
	)
	for _, entry := range entries {
		if effectiveThreadID(entry.ID, entry.ThreadID) != threadID {
			continue
		}
		gone, err := s.removeRecordLocked(entry.ID)
		if err != nil {
			errs = append(errs, err)
		}
		if gone {
			removed++
		}
	}
	if removed > 0 {
		if err := s.saveIndexLocked(); err != nil {
			errs = append(errs, fmt.Errorf("save index: %w", err))
		}
	}
	return removed, errors.Join(errs...)
}

// removeRecordLocked deletes one session's JSON file, drops its index entry, and
// removes its history directory. The index entry stays when the JSON file
// cannot be removed, so the index never lists a session without a file. It
// reports whether the record is gone; the caller saves the index.
func (s *Store) removeRecordLocked(id string) (bool, error) {
	sessionPath, err := safeSessionPath(s.dir, id)
	if err != nil {
		return false, fmt.Errorf("validate session id: %w", err)
	}
	sessionDir, err := safeSessionDir(s.dir, id)
	if err != nil {
		return false, fmt.Errorf("validate session id: %w", err)
	}
	if err := os.Remove(sessionPath); err != nil && !os.IsNotExist(err) {
		return false, fmt.Errorf("delete session file %q: %w", id, err)
	}

	s.dropIndexEntryLocked(id)
	if err := removeAll(sessionDir); err != nil {
		return true, fmt.Errorf("delete session history %q: %w", id, err)
	}
	return true, nil
}

// writeAtomic writes data to a temporary file then renames it.
func (s *Store) writeAtomic(path string, data interface{}) error {
	data64, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}

	if err := fsatomic.WriteFile(path, data64, fileMode); err != nil {
		return fmt.Errorf("write file: %w", err)
	}
	return nil
}

// evictOldestLocked removes the oldest session whose ID is not in protectedIDs
// if more than maxSessions exist. When every entry is protected, nothing is
// removed and the store keeps the excess until a later save.
func (s *Store) evictOldestLocked(protectedIDs []string) error {
	if len(s.index) <= maxSessions {
		return nil
	}

	idx := -1
	for i := len(s.index) - 1; i >= 0; i-- {
		if !slices.Contains(protectedIDs, s.index[i].ID) {
			idx = i
			break
		}
	}
	// Defensive: SaveFork protects at most two IDs, so an over-cap store has a candidate.
	if idx < 0 {
		return nil
	}

	toRemove := s.index[idx]

	sessionPath, err := safeSessionPath(s.dir, toRemove.ID)
	if err != nil {
		return fmt.Errorf("validate evicted session id: %w", err)
	}
	sessionDir, err := safeSessionDir(s.dir, toRemove.ID)
	if err != nil {
		return fmt.Errorf("validate evicted session id: %w", err)
	}
	if err := os.Remove(sessionPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("delete evicted session: %w", err)
	}

	return s.finishRemovalLocked(toRemove.ID, sessionDir)
}

// finishRemovalLocked completes the removal of a session whose JSON file is
// already gone. It drops the session from the index, removes its history
// directory, and persists the index. The index is persisted even when history
// removal fails, so it never lists a session without a JSON file. When both
// removal and the index save fail, both errors are returned.
func (s *Store) finishRemovalLocked(id, sessionDir string) error {
	s.dropIndexEntryLocked(id)

	var historyErr, saveErr error
	if err := removeAll(sessionDir); err != nil {
		historyErr = fmt.Errorf("delete session history: %w", err)
	}
	if err := s.saveIndexLocked(); err != nil {
		saveErr = fmt.Errorf("save index: %w", err)
	}
	return errors.Join(historyErr, saveErr)
}
