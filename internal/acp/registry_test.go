package acp

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

func registrySession(id string) *acpSession {
	return &acpSession{id: id}
}

func TestSessionRegistryZeroValueLifecycle(t *testing.T) {
	var reg sessionRegistry
	a := registrySession("a")
	b := registrySession("b")

	if got, ok := reg.lookup("a"); ok || got != nil {
		t.Fatalf("lookup on zero-value registry = (%v, %v), want (nil, false)", got, ok)
	}
	if err := reg.insert(a); err != nil {
		t.Fatalf("insert(a) error = %v", err)
	}
	if err := reg.insert(a); !errors.Is(err, errSessionExists) {
		t.Fatalf("duplicate insert(a) error = %v, want errSessionExists", err)
	}
	if got, ok := reg.lookup("a"); !ok || got != a {
		t.Fatalf("lookup(a) = (%v, %v), want original descriptor", got, ok)
	}
	if reg.detach("a", b) {
		t.Fatal("detach(a, wrong identity) = true, want false")
	}
	if got, ok := reg.lookup("a"); !ok || got != a {
		t.Fatalf("lookup(a) after wrong-identity detach = (%v, %v), want original", got, ok)
	}
	if !reg.detach("a", a) {
		t.Fatal("detach(a, a) = false, want true")
	}
	if reg.detach("a", a) {
		t.Fatal("second detach(a, a) = true, want false")
	}
	if got, ok := reg.lookup("a"); ok || got != nil {
		t.Fatalf("lookup(a) after detach = (%v, %v), want (nil, false)", got, ok)
	}

	if err := reg.insert(b); err != nil {
		t.Fatalf("insert(b) error = %v", err)
	}
	if err := reg.insert(a); err != nil {
		t.Fatalf("insert(a) after detach error = %v", err)
	}
	drained := reg.drain()
	if len(drained) != 2 || drained[0] != a || drained[1] != b {
		t.Fatalf("drain() = %v, want [a b] sorted by ID", drained)
	}
	if got, ok := reg.lookup("a"); ok || got != nil {
		t.Fatalf("lookup(a) after drain = (%v, %v), want (nil, false)", got, ok)
	}
	if got := reg.drain(); got != nil {
		t.Fatalf("second drain() = %v, want nil", got)
	}
	if err := reg.insert(b); !errors.Is(err, errSessionClosing) {
		t.Fatalf("insert(b) after drain error = %v, want errSessionClosing", err)
	}
	if got, ok := reg.lookup("b"); ok || got != nil {
		t.Fatalf("lookup(b) after drain = (%v, %v), want (nil, false)", got, ok)
	}
}

func TestSessionRegistryDetachIdentitySafeAfterReinsert(t *testing.T) {
	var reg sessionRegistry
	old := registrySession("x")
	if err := reg.insert(old); err != nil {
		t.Fatalf("insert(old) error = %v", err)
	}
	if !reg.detach("x", old) {
		t.Fatal("detach(old) = false, want true")
	}
	newSess := registrySession("x")
	if err := reg.insert(newSess); err != nil {
		t.Fatalf("insert(new) error = %v", err)
	}
	if reg.detach("x", old) {
		t.Fatal("stale detach(old) = true, want false")
	}
	if got, ok := reg.lookup("x"); !ok || got != newSess {
		t.Fatalf("lookup(x) = (%v, %v), want new descriptor", got, ok)
	}
}

func TestSessionRegistryInsertRejectsInvalidDescriptors(t *testing.T) {
	var reg sessionRegistry
	if err := reg.insert(nil); err == nil {
		t.Fatal("insert(nil) error = nil, want error")
	}
	if err := reg.insert(&acpSession{}); err == nil {
		t.Fatal("insert(empty id) error = nil, want error")
	}
	if got := reg.drain(); got != nil {
		t.Fatalf("drain() after rejected inserts = %v, want nil", got)
	}
}

func TestSessionRegistryLoadReservation(t *testing.T) {
	var reg sessionRegistry
	if err := reg.reserveLoad("x"); err != nil {
		t.Fatalf("reserveLoad(x) error = %v", err)
	}
	if err := reg.reserveLoad("x"); !errors.Is(err, errSessionLoading) {
		t.Fatalf("second reserveLoad(x) error = %v, want errSessionLoading", err)
	}
	if err := reg.insert(registrySession("x")); !errors.Is(err, errSessionLoading) {
		t.Fatalf("insert(x) during load error = %v, want errSessionLoading", err)
	}
	if err := reg.reserveDelete("x"); !errors.Is(err, errSessionActive) || !errors.Is(err, errSessionLoading) {
		t.Fatalf("reserveDelete(x) during load error = %v, want active and loading conflicts", err)
	}
	if got, ok := reg.lookup("x"); ok || got != nil {
		t.Fatalf("lookup(x) during load = (%v, %v), want no published session", got, ok)
	}
	sess := registrySession("x")
	if err := reg.publishLoaded(sess); err != nil {
		t.Fatalf("publishLoaded(x) error = %v", err)
	}
	if got, ok := reg.lookup("x"); !ok || got != sess {
		t.Fatalf("lookup(x) after publish = (%v, %v), want published descriptor", got, ok)
	}
	if err := reg.reserveLoad("x"); !errors.Is(err, errSessionActive) {
		t.Fatalf("reserveLoad(x) on active session error = %v, want errSessionActive", err)
	}

	if err := reg.reserveLoad("y"); err != nil {
		t.Fatalf("reserveLoad(y) error = %v", err)
	}
	reg.releaseLoad("y")
	if err := reg.insert(registrySession("y")); err != nil {
		t.Fatalf("insert(y) after releaseLoad error = %v", err)
	}
}

func TestSessionRegistryDrainDuringLoad(t *testing.T) {
	var reg sessionRegistry
	if err := reg.reserveLoad("x"); err != nil {
		t.Fatalf("reserveLoad(x) error = %v", err)
	}
	if got := reg.drain(); got != nil {
		t.Fatalf("drain() during load = %v, want nil", got)
	}
	if err := reg.publishLoaded(registrySession("x")); !errors.Is(err, errSessionClosing) {
		t.Fatalf("publishLoaded(x) after drain error = %v, want errSessionClosing", err)
	}
	if err := reg.reserveLoad("x"); !errors.Is(err, errSessionClosing) {
		t.Fatalf("reserveLoad(x) after drain error = %v, want errSessionClosing", err)
	}
}

func TestSessionRegistryConcurrentDuplicateInsert(t *testing.T) {
	var reg sessionRegistry
	const n = 32
	candidates := make([]*acpSession, n)
	for i := range candidates {
		candidates[i] = registrySession("same")
	}
	results := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range candidates {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i] = reg.insert(candidates[i])
		}(i)
	}
	close(start)
	wg.Wait()

	winnerIdx := -1
	for i, err := range results {
		switch {
		case err == nil:
			if winnerIdx != -1 {
				t.Fatalf("insert succeeded for indices %d and %d, want exactly one winner", winnerIdx, i)
			}
			winnerIdx = i
		case !errors.Is(err, errSessionExists):
			t.Errorf("insert[%d] error = %v, want errSessionExists", i, err)
		}
	}
	if winnerIdx == -1 {
		t.Fatal("no insert succeeded")
	}
	got, ok := reg.lookup("same")
	if !ok || got != candidates[winnerIdx] {
		t.Fatalf("lookup(same) = (%v, %v), want winner %d", got, ok, winnerIdx)
	}
}

func TestSessionRegistryConcurrentLifecycle(t *testing.T) {
	var reg sessionRegistry
	const (
		workers    = 16
		iterations = 100
	)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("session-%d", i%4)
			for j := 0; j < iterations; j++ {
				sess := registrySession(id)
				err := reg.insert(sess)
				if err != nil && !errors.Is(err, errSessionExists) && !errors.Is(err, errSessionClosing) {
					t.Errorf("insert(%q) error = %v", id, err)
					return
				}
				if err == nil {
					if !reg.detach(id, sess) {
						if got, ok := reg.lookup(id); ok && got == sess {
							t.Errorf("detach(%q) could not remove its own inserted descriptor", id)
							return
						}
					}
				}
				if reg.detach(id, registrySession(id)) {
					t.Errorf("stale detach(%q) removed a live descriptor", id)
					return
				}
				if got, ok := reg.lookup(id); ok && got == nil {
					t.Errorf("lookup(%q) returned nil descriptor with ok=true", id)
					return
				}
				if j%13 == 0 {
					for _, drained := range reg.drain() {
						if drained == nil {
							t.Errorf("drain returned nil descriptor")
							return
						}
					}
				}
			}
		}(i)
	}
	wg.Wait()
	if got := reg.drain(); len(got) > 4 {
		t.Errorf("drain after workers = %d entries, want at most 4", len(got))
	}
	if got := reg.drain(); got != nil {
		t.Errorf("second drain = %v, want nil", got)
	}
}

func TestSessionRegistryDrainSealsTerminal(t *testing.T) {
	var reg sessionRegistry
	a := registrySession("a")
	if err := reg.insert(a); err != nil {
		t.Fatalf("insert(a) error = %v", err)
	}
	drained := reg.drain()
	if len(drained) != 1 || drained[0] != a {
		t.Fatalf("drain() = %v, want [a]", drained)
	}
	if got, ok := reg.lookup("a"); ok || got != nil {
		t.Fatalf("lookup(a) after drain = (%v, %v), want (nil, false)", got, ok)
	}
	if got := reg.drain(); got != nil {
		t.Fatalf("second drain() = %v, want nil", got)
	}
	if err := reg.insert(registrySession("late")); !errors.Is(err, errSessionClosing) {
		t.Fatalf("insert(late) after drain error = %v, want errSessionClosing", err)
	}
	if err := reg.insert(registrySession("a")); !errors.Is(err, errSessionClosing) {
		t.Fatalf("insert(a) after drain error = %v, want errSessionClosing", err)
	}
	if got, ok := reg.lookup("late"); ok || got != nil {
		t.Fatalf("lookup(late) after rejected insert = (%v, %v), want (nil, false)", got, ok)
	}
	if reg.detach("a", a) {
		t.Fatal("detach(a) after drain = true, want false")
	}
}

func TestSessionRegistryEmptyDrainSealsTerminal(t *testing.T) {
	var reg sessionRegistry
	if got := reg.drain(); got != nil {
		t.Fatalf("drain() on empty registry = %v, want nil", got)
	}
	if err := reg.insert(registrySession("late")); !errors.Is(err, errSessionClosing) {
		t.Fatalf("insert(late) after empty drain error = %v, want errSessionClosing", err)
	}
	if err := reg.reserveDelete("late"); !errors.Is(err, errSessionClosing) {
		t.Fatalf("reserveDelete(late) after empty drain error = %v, want errSessionClosing", err)
	}
}

func TestSessionRegistryTerminalRejectsDeleteReservation(t *testing.T) {
	var reg sessionRegistry
	if err := reg.reserveDelete("held"); err != nil {
		t.Fatalf("reserveDelete(held) error = %v", err)
	}
	active := registrySession("active")
	if err := reg.insert(active); err != nil {
		t.Fatalf("insert(active) error = %v", err)
	}
	drained := reg.drain()
	if len(drained) != 1 || drained[0] != active {
		t.Fatalf("drain() = %v, want [active]", drained)
	}
	for _, id := range []string{"late", "held"} {
		if err := reg.reserveDelete(id); !errors.Is(err, errSessionClosing) {
			t.Errorf("reserveDelete(%q) after drain error = %v, want errSessionClosing", id, err)
		}
		err := reg.insert(registrySession(id))
		if !errors.Is(err, errSessionClosing) {
			t.Errorf("insert(%q) after drain error = %v, want errSessionClosing", id, err)
		}
		if errors.Is(err, errSessionDeleting) {
			t.Errorf("insert(%q) after drain error = %v, terminal state must win over reservation", id, err)
		}
	}
	reg.releaseDelete("held")
	reg.releaseDelete("held")
	reg.mu.Lock()
	_, held := reg.deleting["held"]
	remaining := len(reg.deleting)
	reg.mu.Unlock()
	if held || remaining != 0 {
		t.Errorf("deleting reservations after release = %d (held present: %v), want cleared", remaining, held)
	}
}

func TestSessionRegistryDrainRacesInsert(t *testing.T) {
	for i := 0; i < 100; i++ {
		var reg sessionRegistry
		sess := registrySession(fmt.Sprintf("session-%d", i))
		insertErr := make(chan error, 1)
		drained := make(chan []*acpSession, 1)
		start := make(chan struct{})
		go func() {
			<-start
			insertErr <- reg.insert(sess)
		}()
		go func() {
			<-start
			drained <- reg.drain()
		}()
		close(start)
		err := <-insertErr
		got := <-drained
		switch {
		case err == nil:
			if len(got) != 1 || got[0] != sess {
				t.Fatalf("iteration %d: insert won but drain returned %v, want [session]", i, got)
			}
		case errors.Is(err, errSessionClosing):
			if len(got) != 0 {
				t.Fatalf("iteration %d: drained registry returned %v, want empty", i, got)
			}
		default:
			t.Fatalf("iteration %d: insert error = %v, want nil or errSessionClosing", i, err)
		}
	}
}
