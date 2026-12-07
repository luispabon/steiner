package agent

import (
	"sync"
	"sync/atomic"
)

// VisionState describes whether a model alias is known to support image input.
type VisionState int

// VisionUnknown means capability has not been derived or latched yet.
// VisionCapable means the model accepts images. VisionIncapable means the
// model rejects images, either by config/models.dev or a runtime 400 latch.
const (
	VisionUnknown VisionState = iota
	VisionCapable
	VisionIncapable
)

// visionNotificationState holds notification state shared by the session tracker
// and its active-run snapshots.
type visionNotificationState struct {
	mu      sync.Mutex
	aliases map[string]bool
}

// visionRouteState is the immutable vision routing configuration: whether a
// vision sub-agent is available and the model alias automatic routing targets.
type visionRouteState struct {
	available bool
	alias     string
}

// VisionCapabilities tracks per-model vision capability for one session.
type VisionCapabilities struct {
	mu       sync.RWMutex
	byAlias  map[string]VisionState
	notified *visionNotificationState
	route    atomic.Pointer[visionRouteState]
	session  *VisionCapabilities
}

// NewVisionCapabilities creates a new vision capabilities tracker for a session.
// subAgentConfigured indicates whether a sub-agent is configured to handle vision requests.
func NewVisionCapabilities(subAgentConfigured bool) *VisionCapabilities {
	capabilities := &VisionCapabilities{
		byAlias:  make(map[string]VisionState),
		notified: &visionNotificationState{aliases: make(map[string]bool)},
	}
	capabilities.SetVisionRoute(subAgentConfigured, "")
	return capabilities
}

// SnapshotWithSubAgentConfigured creates an independent active-run tracker
// with frozen routing availability and the source's route alias. Derived
// capability state is copied, so a latch recorded during the run changes the
// snapshot's SubAgentConfigured result and propagates back to the session
// tracker; notification state remains shared for once-per-session diagnostics.
func (v *VisionCapabilities) SnapshotWithSubAgentConfigured(configured bool) *VisionCapabilities {
	if v == nil {
		return nil
	}

	v.mu.RLock()
	byAlias := make(map[string]VisionState, len(v.byAlias))
	for alias, state := range v.byAlias {
		byAlias[alias] = state
	}
	notified := v.notified
	v.mu.RUnlock()

	route := v.route.Load()
	alias := ""
	if route != nil {
		alias = route.alias
	}

	session := v
	if v.session != nil {
		session = v.session
	}
	snapshot := &VisionCapabilities{
		byAlias:  byAlias,
		notified: notified,
		session:  session,
	}
	snapshot.SetVisionRoute(configured, alias)
	return snapshot
}

// SetDerived sets the vision state for an alias based on model resolution (config or models.dev).
// Does not override a prior VisionIncapable latch (runtime capability discovery takes precedence).
// If not already latched to VisionIncapable, updates the state (including overwriting Unknown/Capable).
func (v *VisionCapabilities) SetDerived(alias string, s VisionState) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if current, exists := v.byAlias[alias]; exists && current == VisionIncapable {
		// Latch prevents overwriting
		return
	}
	v.byAlias[alias] = s
}

// Get returns the vision state for an alias, defaulting to VisionUnknown if not yet set.
func (v *VisionCapabilities) Get(alias string) VisionState {
	v.mu.RLock()
	defer v.mu.RUnlock()
	if state, exists := v.byAlias[alias]; exists {
		return state
	}
	return VisionUnknown
}

// LatchIncapable sets the vision state to VisionIncapable for an alias.
// Returns true if this is a change (was not already VisionIncapable), false otherwise.
func (v *VisionCapabilities) LatchIncapable(alias string) bool {
	v.mu.Lock()
	if current, exists := v.byAlias[alias]; exists && current == VisionIncapable {
		v.mu.Unlock()
		return false // Already latched
	}
	v.byAlias[alias] = VisionIncapable
	v.mu.Unlock()

	if v.session != nil {
		v.session.LatchIncapable(alias)
	}
	return true // State changed
}

// TakeNotify returns true exactly once per alias, then false on all subsequent calls.
// Used to emit "we discovered this model can't see images" diagnostics exactly once per session per alias.
func (v *VisionCapabilities) TakeNotify(alias string) bool {
	v.notified.mu.Lock()
	defer v.notified.mu.Unlock()
	if v.notified.aliases[alias] {
		return false
	}
	v.notified.aliases[alias] = true
	return true
}

// SetVisionRoute records whether a vision sub-agent is available and which
// model alias automatic routing targets. SubAgentConfigured combines this
// state with the alias's current capability, so a runtime latch changes
// availability without another sync.
func (v *VisionCapabilities) SetVisionRoute(available bool, alias string) {
	v.route.Store(&visionRouteState{available: available, alias: alias})
}

// SubAgentConfigured reports whether automatic image routing is currently
// usable. It requires an available sub-agent and, when a route alias is set, a
// route that is not known to reject images.
func (v *VisionCapabilities) SubAgentConfigured() bool {
	route := v.route.Load()
	if route == nil || !route.available {
		return false
	}
	return route.alias == "" || v.Get(route.alias) != VisionIncapable
}

// VisionStateFromPtr is a helper that converts a *bool to VisionState.
// nil → VisionUnknown, *false → VisionIncapable, *true → VisionCapable.
func VisionStateFromPtr(p *bool) VisionState {
	if p == nil {
		return VisionUnknown
	}
	if *p {
		return VisionCapable
	}
	return VisionIncapable
}
