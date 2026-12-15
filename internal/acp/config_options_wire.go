package acp

import (
	"context"
	"reflect"
	"sync"

	sdk "github.com/caelis-labs/acp-go-sdk"
)

// configOptionCoordinator records the config option state last sent to a
// session client and serializes host-publication reconciliation with incoming
// config option and mode updates. Held under mu, a set or refresh agrees on
// whether the host exists and updates the sent state before emitting, keeping
// notifications ordered and duplicate-free.
type configOptionCoordinator struct {
	store *configOptionStore

	mu          sync.Mutex
	lastOptions []sdk.SessionConfigOption
	lastMode    sdk.SessionModeId
	hasOptions  bool
	hasMode     bool
}

func newConfigOptionCoordinator(store *configOptionStore) *configOptionCoordinator {
	return &configOptionCoordinator{store: store}
}

// recordInitial marks the initial session response as sent.
func (c *configOptionCoordinator) recordInitial(options []sdk.SessionConfigOption) {
	c.lastOptions = append([]sdk.SessionConfigOption(nil), options...)
	mode, ok := currentModeValue(options)
	c.lastMode = mode
	c.hasMode = ok
	c.hasOptions = true
}

// updatesLocked returns the updates needed to publish options, always emitting
// the config option list when forceConfig is set. Mode changes emit
// current_mode_update before the config option list.
func (c *configOptionCoordinator) updatesLocked(options []sdk.SessionConfigOption, forceConfig bool) []sdk.SessionUpdate {
	var updates []sdk.SessionUpdate
	mode, hasMode := currentModeValue(options)
	if hasMode && (!c.hasMode || mode != c.lastMode) {
		updates = append(updates, sdk.SessionUpdate{CurrentModeUpdate: &sdk.SessionCurrentModeUpdate{
			SessionUpdate: "current_mode_update",
			CurrentModeId: mode,
		}})
		c.lastMode = mode
		c.hasMode = true
	}
	if forceConfig || !c.hasOptions || !reflect.DeepEqual(options, c.lastOptions) {
		updates = append(updates, sdk.SessionUpdate{ConfigOptionUpdate: &sdk.SessionConfigOptionUpdate{
			SessionUpdate: "config_option_update",
			ConfigOptions: options,
		}})
		c.lastOptions = append([]sdk.SessionConfigOption(nil), options...)
		c.hasOptions = true
	}
	return updates
}

func emitConfigUpdates(emit func([]sdk.SessionUpdate) error, updates []sdk.SessionUpdate) error {
	if len(updates) == 0 || emit == nil {
		return nil
	}
	return emit(updates)
}

// configCoordinator returns the descriptor's config option coordinator,
// creating one lazily for descriptors built directly in tests.
func (s *acpSession) configCoordinator() *configOptionCoordinator {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.configCoord == nil {
		s.configCoord = newConfigOptionCoordinator(newConfigOptionStore(s.preConfig))
	}
	return s.configCoord
}

// initialConfigOptions returns the pre-host option list and records it as sent
// in the session/new response.
func (s *acpSession) initialConfigOptions() []sdk.SessionConfigOption {
	coord := s.configCoordinator()
	coord.mu.Lock()
	defer coord.mu.Unlock()
	options := coord.store.options()
	coord.recordInitial(options)
	return options
}

// setConfigOption applies one selection before or after the host exists and
// emits the resulting updates while still holding the coordinator lock.
func (s *acpSession) setConfigOption(ctx context.Context, id sdk.SessionConfigId, value sdk.SessionConfigValueId, emit func([]sdk.SessionUpdate) error) ([]sdk.SessionConfigOption, error) {
	coord := s.configCoordinator()
	coord.mu.Lock()
	defer coord.mu.Unlock()
	host := s.sessionHost()
	var (
		options []sdk.SessionConfigOption
		err     error
	)
	if host == nil {
		options, err = coord.store.set(id, value)
	} else {
		options, err = applyOption(ctx, host, id, value)
	}
	if err != nil {
		return nil, err
	}
	updates := coord.updatesLocked(options, false)
	if err := emitConfigUpdates(emit, updates); err != nil {
		return nil, err
	}
	return options, nil
}

// applyPendingConfigOptions replays pre-host selections against the published
// host and emits the reconciled option list when any selection was pending or
// the reconciled list differs from what was last sent. It returns the ids of
// pending selections the host no longer offers so the caller can report them.
// The caller holds coord.mu so host publication and config updates stay
// ordered.
func (s *acpSession) applyPendingConfigOptions(ctx context.Context, coord *configOptionCoordinator, host configOptionHost, emit func([]sdk.SessionUpdate) error) ([]sdk.SessionConfigId, error) {
	pending := coord.store.pendingCount() > 0
	options, dropped, err := coord.store.applyPending(ctx, host)
	if err != nil {
		if options = buildHostConfigOptions(host); options == nil {
			options = coord.store.options()
		}
	}
	updates := coord.updatesLocked(options, pending)
	if emitErr := emitConfigUpdates(emit, updates); emitErr != nil && err == nil {
		err = emitErr
	}
	return dropped, err
}

// refreshConfigOptionUpdates recomputes the current option list from the live
// host (or the pre-host store) and emits any changes since the last publish.
func (s *acpSession) refreshConfigOptionUpdates(emit func([]sdk.SessionUpdate) error) error {
	coord := s.configCoordinator()
	coord.mu.Lock()
	defer coord.mu.Unlock()
	host := s.sessionHost()
	var options []sdk.SessionConfigOption
	if host != nil {
		options = buildHostConfigOptions(host)
	} else {
		options = coord.store.options()
	}
	return emitConfigUpdates(emit, coord.updatesLocked(options, false))
}
