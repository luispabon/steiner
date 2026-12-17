package main

import (
	"errors"
	"fmt"
	"sync"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/interactive"
)

type delegationCanceller struct {
	s *delegation.Supervisor
	// current resolves the live supervisor of an interactive session, whose
	// epoch an accepted clear replaces. Nil pins s.
	current func() *delegation.Supervisor
}

// supervisor returns the supervisor to cancel through.
func (d delegationCanceller) supervisor() *delegation.Supervisor {
	if d.current != nil {
		return d.current()
	}
	return d.s
}

func (d delegationCanceller) CancelAgent(agentID string, discard bool) error {
	sup := d.supervisor()
	if sup == nil {
		return errors.New("no active delegate cancellation available")
	}
	if agentID == "" {
		return errors.New("cancel delegate: agent id required")
	}
	switch sup.CancelAgent(agentID, discard, delegation.CancelCauseUser) {
	case delegation.CancelAccepted:
		return nil
	case delegation.CancelAlreadyFinished:
		return fmt.Errorf("delegate %q already finished; worktree retained", agentID)
	default:
		return fmt.Errorf("no active delegate %q", agentID)
	}
}

func (d delegationCanceller) CancelAll() error {
	sup := d.supervisor()
	if sup == nil {
		return errors.New("no active delegate cancellation available")
	}
	sup.CancelAll(delegation.CancelCauseUser)
	return nil
}

// interactiveDelegation binds the interactive session's live delegation epoch.
// Session dependencies are built before the session exists, so a resolver
// installed in them reads the session through this holder and follows an
// accepted clear instead of the epoch the process started with.
type interactiveDelegation struct {
	mu      sync.RWMutex
	sess    *interactive.Session
	startup *interactive.DelegationRuntime
}

func (b *interactiveDelegation) bind(sess *interactive.Session) {
	b.mu.Lock()
	b.sess = sess
	b.mu.Unlock()
}

// current returns the session's live epoch, or the startup binding before the
// session exists.
func (b *interactiveDelegation) current() *interactive.DelegationRuntime {
	b.mu.RLock()
	sess := b.sess
	b.mu.RUnlock()
	if sess == nil {
		return b.startup
	}
	return sess.CurrentDelegation()
}

func (b *interactiveDelegation) supervisor() *delegation.Supervisor {
	return delegationSupervisorOf(b.current())
}

// newDelegationRuntime builds one delegation epoch from the runtime's
// composition settings. Each epoch owns its supervisor, child stores and
// controller, so a cleared conversation numbers and tracks its children
// independently of the epoch before it.
func newDelegationRuntime(cfg config.Config) *interactive.DelegationRuntime {
	controller := delegation.NewActiveController()
	return &interactive.DelegationRuntime{
		Supervisor:         delegation.NewSupervisor(delegation.SupervisorOptions{MaxParallel: max(cfg.SubAgent.MaxParallel, 1), Controller: controller}),
		SessionStore:       delegation.NewSessionStore(),
		CacheKeyStore:      delegation.NewCacheKeyStore(),
		ActiveController:   controller,
		AdvisorBudgetStore: delegation.NewAdvisorBudgetStore(),
	}
}

// delegationRuntimeOf projects a runtime's startup delegation fields into the
// epoch its session starts in.
func delegationRuntimeOf(rt cliRuntime) *interactive.DelegationRuntime {
	if rt.delegationSupervisor == nil {
		return nil
	}
	return &interactive.DelegationRuntime{
		Supervisor:         rt.delegationSupervisor,
		SessionStore:       rt.delegationSessionStore,
		CacheKeyStore:      rt.delegationCacheKeyStore,
		ActiveController:   rt.delegationActiveController,
		AdvisorBudgetStore: rt.delegationAdvisorBudgetStore,
	}
}

// delegationSupervisorOf returns one delegation epoch's supervisor, or nil.
func delegationSupervisorOf(epoch *interactive.DelegationRuntime) *delegation.Supervisor {
	if epoch == nil {
		return nil
	}
	return epoch.Supervisor
}

// withDelegation returns the runtime bound to one delegation epoch, so a run's
// child handlers, child stores and ordered ID reservation all come from it.
func (rt cliRuntime) withDelegation(epoch *interactive.DelegationRuntime) cliRuntime {
	rt.delegationSupervisor = epoch.Supervisor
	rt.delegationSessionStore = epoch.SessionStore
	rt.delegationCacheKeyStore = epoch.CacheKeyStore
	rt.delegationActiveController = epoch.ActiveController
	rt.delegationAdvisorBudgetStore = epoch.AdvisorBudgetStore
	return rt
}
