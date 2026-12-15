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
	if got := reg.drain(); got != nil {
		t.Fatalf("drain on zero-value registry = %v, want nil", got)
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
	if err := reg.insert(b); err != nil {
		t.Fatalf("insert(b) after drain error = %v", err)
	}
	if got, ok := reg.lookup("b"); !ok || got != b {
		t.Fatalf("lookup(b) after reinsert = (%v, %v), want b", got, ok)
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
				if err != nil && !errors.Is(err, errSessionExists) {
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
