package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/luispabon/steiner/internal/filelock"
)

// acquireIndex locks the store mutex, takes the cross-process index lock, and
// reloads the index so the in-memory copy includes writes from other processes.
// Every index read or update goes through it, so callers must pass the returned
// lock to releaseIndex.
func (s *Store) acquireIndex(ctx context.Context) (*filelock.Lock, error) {
	s.mu.Lock()
	lock, err := filelock.Acquire(ctx, filepath.Join(s.dir, indexLockFile))
	if err != nil {
		s.mu.Unlock()
		return nil, fmt.Errorf("acquire index lock: %w", err)
	}
	// An unsupported lock means another process can modify the index
	// concurrently. This package has no warning sink, and stderr output is
	// forbidden while the TUI owns the terminal, so degraded locking is not
	// reported here.
	if err := s.loadIndex(); err != nil {
		s.releaseIndex(lock)
		return nil, fmt.Errorf("load index: %w", err)
	}
	return lock, nil
}

// releaseIndex drops the index lock and the store mutex. A close failure only
// leaks the lock file descriptor for the rest of the process lifetime, and the
// kernel still releases the lock with that descriptor, so the error is not
// surfaced: this package has no warning sink and must not write to stderr while
// the TUI owns the terminal.
func (s *Store) releaseIndex(lock *filelock.Lock) {
	_ = lock.Release() // intentional: a close failure cannot leave the index locked
	s.mu.Unlock()
}

// loadIndex replaces the cached index with the index file's contents. A missing
// file yields an empty index.
func (s *Store) loadIndex() error {
	indexPath := filepath.Join(s.dir, indexFile)
	data, err := os.ReadFile(indexPath)
	if err != nil {
		if os.IsNotExist(err) {
			s.index = []IndexEntry{}
			return nil
		}
		return err
	}

	var entries []IndexEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	// Drop entries whose IDs could escape the store directory.
	s.index = make([]IndexEntry, 0, len(entries))
	for _, e := range entries {
		if _, err := safeSessionPath(s.dir, e.ID); err != nil {
			continue
		}
		s.index = append(s.index, e)
	}

	return nil
}

// updateIndexLocked adds or updates an index entry and sorts newest-first.
func (s *Store) updateIndexLocked(session Session) error {
	entry := IndexEntry{
		ID:          session.ID,
		CreatedAt:   session.CreatedAt,
		UpdatedAt:   session.UpdatedAt,
		Title:       session.Title,
		Model:       session.Model,
		Group:       session.Group,
		ThreadID:    session.ThreadID,
		ProjectRoot: session.ProjectRoot,
	}

	for i, e := range s.index {
		if e.ID == session.ID {
			s.index[i] = entry
			sort.Slice(s.index, func(i, j int) bool {
				return s.index[i].UpdatedAt.After(s.index[j].UpdatedAt)
			})
			return s.saveIndexLocked()
		}
	}

	s.index = append(s.index, entry)
	sort.Slice(s.index, func(i, j int) bool {
		return s.index[i].UpdatedAt.After(s.index[j].UpdatedAt)
	})

	return s.saveIndexLocked()
}

// dropIndexEntryLocked removes id's index entry when present.
func (s *Store) dropIndexEntryLocked(id string) {
	for i, entry := range s.index {
		if entry.ID == id {
			s.index = append(s.index[:i], s.index[i+1:]...)
			return
		}
	}
}

// saveIndexLocked writes the index file atomically.
func (s *Store) saveIndexLocked() error {
	indexPath := filepath.Join(s.dir, indexFile)
	return s.writeAtomic(indexPath, s.index)
}
