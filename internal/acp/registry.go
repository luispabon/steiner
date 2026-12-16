package acp

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
)

// errSessionExists reports a duplicate session ID insertion. The existing
// descriptor is left in place.
var errSessionExists = errors.New("session already exists")

// errSessionActive reports a delete request for a session still tracked by the
// connection, including one whose close is in flight.
var errSessionActive = errors.New("session is active")

// errSessionDeleting reports an insert or second delete while a delete
// reservation is held for the same ID.
var errSessionDeleting = errors.New("session deletion in progress")

// errSessionLoading reports a load, delete, or insert that conflicts with a
// load reservation held for the same ID.
var errSessionLoading = errors.New("session is loading")

// sessionRegistry tracks one connection's ACP sessions. The zero value is
// ready to use and all methods are safe for concurrent use. Registry methods
// only guard the map: callers must run file I/O, config loads, factory builds,
// and host calls outside the registry lock. drain detaches every descriptor,
// seals the registry closed in the same critical section, and returns the
// detached descriptors so callers can release hosts after the lock is released.
// A closed registry rejects inserts and new delete reservations with
// errSessionClosing; releases of earlier reservations still succeed.
type sessionRegistry struct {
	mu       sync.Mutex
	sessions map[string]*acpSession
	deleting map[string]struct{}
	loading  map[string]struct{}
	closed   bool
}

// reserveLoad atomically claims id for an in-flight session load. The
// descriptor is not published until the load's replay finishes, so an active
// session, another load, or a delete of the same ID conflicts here instead of
// interleaving with replay.
func (r *sessionRegistry) reserveLoad(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return fmt.Errorf("%w: %q", errSessionClosing, id)
	}
	if _, active := r.sessions[id]; active {
		return fmt.Errorf("%w: %q", errSessionActive, id)
	}
	if _, deleting := r.deleting[id]; deleting {
		return fmt.Errorf("%w: %q", errSessionDeleting, id)
	}
	if r.loading == nil {
		r.loading = make(map[string]struct{})
	}
	if _, loading := r.loading[id]; loading {
		return fmt.Errorf("%w: %q", errSessionLoading, id)
	}
	r.loading[id] = struct{}{}
	return nil
}

// releaseLoad clears a load reservation without publishing a descriptor.
func (r *sessionRegistry) releaseLoad(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.loading, id)
}

// insert publishes sess under its ID. It atomically rejects a duplicate ID with
// errSessionExists, leaving the existing session in place, so a newly built
// descriptor never replaces a live one. Once drain seals the registry, insert
// fails with errSessionClosing so a late handler cannot publish an orphaned
// descriptor.
func (r *sessionRegistry) insert(sess *acpSession) error {
	return r.insertSession(sess, false)
}

// publishLoaded consumes the load reservation and publishes sess under its ID
// in one critical section, so a concurrent load or delete never sees a
// half-published session and no loader can slip in between replay and publish.
func (r *sessionRegistry) publishLoaded(sess *acpSession) error {
	return r.insertSession(sess, true)
}

func (r *sessionRegistry) insertSession(sess *acpSession, fromLoad bool) error {
	if sess == nil {
		return errors.New("insert session: nil session")
	}
	if sess.id == "" {
		return errors.New("insert session: session id is required")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return fmt.Errorf("%w: %q", errSessionClosing, sess.id)
	}
	if r.sessions == nil {
		r.sessions = make(map[string]*acpSession)
	}
	if _, deleting := r.deleting[sess.id]; deleting {
		return fmt.Errorf("%w: %q", errSessionDeleting, sess.id)
	}
	_, loading := r.loading[sess.id]
	if fromLoad && !loading {
		return fmt.Errorf("publish loaded session %q: load reservation is missing", sess.id)
	}
	if !fromLoad && loading {
		return fmt.Errorf("%w: %q", errSessionLoading, sess.id)
	}
	if _, exists := r.sessions[sess.id]; exists {
		return fmt.Errorf("%w: %q", errSessionExists, sess.id)
	}
	r.sessions[sess.id] = sess
	if fromLoad {
		delete(r.loading, sess.id)
	}
	return nil
}

// lookup returns the live descriptor for id, or nil and false when absent.
func (r *sessionRegistry) lookup(id string) (*acpSession, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sess, ok := r.sessions[id]
	return sess, ok
}

// childOwner returns the protocol of the registered session that owns the child
// session id "<sessionID>:<agentID>". Agent ids contain no colon, so the last
// colon splits off the parent id. It reports false for any other id.
func (r *sessionRegistry) childOwner(id string) (*sessionProtocol, bool) {
	i := strings.LastIndex(id, ":")
	if i <= 0 {
		return nil, false
	}
	parent, ok := r.lookup(id[:i])
	if !ok {
		return nil, false
	}
	proto := parent.protocolSnapshot()
	if proto == nil {
		return nil, false
	}
	if _, _, isChild := proto.delegations.isChild(id); !isChild {
		return nil, false
	}
	return proto, true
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

// reserveDelete atomically checks that id is not active and marks it as being
// deleted. While the reservation is held, insert refuses the same ID, so a
// delete cannot race a reload or a new descriptor publication. Callers must
// pair a successful reservation with releaseDelete after the disk I/O. Once
// drain seals the registry, a late handler cannot start a new delete; earlier
// reservations can still be released.
func (r *sessionRegistry) reserveDelete(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return fmt.Errorf("%w: %q", errSessionClosing, id)
	}
	if _, active := r.sessions[id]; active {
		return fmt.Errorf("%w: %q", errSessionActive, id)
	}
	if _, loading := r.loading[id]; loading {
		// DeleteSession maps errSessionActive to -32600 without a separate
		// loading case, so a delete during a load still conflicts as invalid.
		return fmt.Errorf("%w: %w: %q", errSessionActive, errSessionLoading, id)
	}
	if r.deleting == nil {
		r.deleting = make(map[string]struct{})
	}
	if _, deleting := r.deleting[id]; deleting {
		return fmt.Errorf("%w: %q", errSessionDeleting, id)
	}
	r.deleting[id] = struct{}{}
	return nil
}

// releaseDelete clears a delete reservation. It is safe to call when the
// reservation is absent.
func (r *sessionRegistry) releaseDelete(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.deleting, id)
}

// drain atomically seals the registry and removes and returns every tracked
// session, sorted by ID. The seal and the detach share one critical section so
// no insert can slip in between them. The returned slice is a snapshot of the
// descriptors; callers close any hosts after drain returns so no host call runs
// under the registry lock.
func (r *sessionRegistry) drain() []*acpSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	clear(r.loading)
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
