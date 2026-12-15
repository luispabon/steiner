package acp

import (
	"errors"
	"fmt"
	"sort"
	"sync"
)

// errSessionExists reports a duplicate session ID insertion. The existing
// descriptor is left in place.
var errSessionExists = errors.New("session already exists")

// sessionRegistry tracks one connection's ACP sessions. The zero value is
// ready to use and all methods are safe for concurrent use. Registry methods
// only guard the map: callers must run file I/O, config loads, factory builds,
// and host calls outside the registry lock. drain detaches every descriptor and
// returns them so callers can release hosts after the lock is released.
type sessionRegistry struct {
	mu       sync.Mutex
	sessions map[string]*acpSession
}

// insert publishes sess under its ID. It atomically rejects a duplicate ID with
// errSessionExists, leaving the existing session in place, so a newly built
// descriptor never replaces a live one.
func (r *sessionRegistry) insert(sess *acpSession) error {
	if sess == nil {
		return errors.New("insert session: nil session")
	}
	if sess.id == "" {
		return errors.New("insert session: session id is required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		r.sessions = make(map[string]*acpSession)
	}
	if _, exists := r.sessions[sess.id]; exists {
		return fmt.Errorf("%w: %q", errSessionExists, sess.id)
	}
	r.sessions[sess.id] = sess
	return nil
}

// lookup returns the live descriptor for id, or nil and false when absent.
func (r *sessionRegistry) lookup(id string) (*acpSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sess, ok := r.sessions[id]
	return sess, ok
}

// detach removes id only when the registry maps it to expected. A stale caller
// holding an older descriptor with the same ID cannot detach a newer session
// inserted after that descriptor was removed. It reports whether a removal
// happened.
func (r *sessionRegistry) detach(id string, expected *acpSession) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	current, ok := r.sessions[id]
	if !ok || current != expected {
		return false
	}
	delete(r.sessions, id)
	return true
}

// drain atomically removes and returns every tracked session, sorted by ID.
// The returned slice is a snapshot of the descriptors; callers close any hosts
// after drain returns so no host call runs under the registry lock.
func (r *sessionRegistry) drain() []*acpSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.sessions) == 0 {
		return nil
	}
	out := make([]*acpSession, 0, len(r.sessions))
	for _, sess := range r.sessions {
		out = append(out, sess)
	}
	clear(r.sessions)
	sort.Slice(out, func(i, j int) bool { return out[i].id < out[j].id })
	return out
}
