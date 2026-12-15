package acp

import (
	"context"
	"errors"
	"fmt"
	"sync"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/provider"
)

// Session config option ids advertised on new and load responses, plus the
// custom category names ACP reserves no category for.
const (
	configOptionMode          sdk.SessionConfigId = "mode"
	configOptionModel         sdk.SessionConfigId = "model"
	configOptionThoughtLevel  sdk.SessionConfigId = "thought_level"
	configOptionProfile       sdk.SessionConfigId = "profile"
	configOptionOrchestration sdk.SessionConfigId = "orchestration"

	configOptionCategoryProfile       sdk.SessionConfigOptionCategory = "_profile"
	configOptionCategoryOrchestration sdk.SessionConfigOptionCategory = "_orchestration"

	// configOptionDefaultValue selects the provider default reasoning effort.
	configOptionDefaultValue sdk.SessionConfigValueId = "default"
)

// errInvalidConfigOption marks a config option update naming an unknown option
// id or a value the currently offered option set does not contain. Wiring maps
// it to the ACP invalid-params error (-32602).
var errInvalidConfigOption = errors.New("invalid config option")

// errNoActiveModel reports a thought_level update when the session has no
// active model to carry the reasoning override.
var errNoActiveModel = errors.New("session has no active model")

// configOptionHost is the live host surface config options read and drive.
// SessionHost satisfies it; tests wrap a scripted interactive session.
type configOptionHost interface {
	Session() *interactive.Session
	ModelChoices() []modelcatalog.ModelChoice
	ResolveModel(alias string) (provider.ResolvedModel, error)
}

// validateConfigOption reports an errInvalidConfigOption when id is not an
// offered option or value is not one of that option's offered values.
func validateConfigOption(options []sdk.SessionConfigOption, id sdk.SessionConfigId, value sdk.SessionConfigValueId) error {
	for _, opt := range options {
		if opt.Select == nil || opt.Select.Id != id {
			continue
		}
		if selectOffersValue(opt.Select.Options, value) {
			return nil
		}
		return fmt.Errorf("config option %q: value %q is not offered: %w", id, value, errInvalidConfigOption)
	}
	return fmt.Errorf("config option %q: unknown: %w", id, errInvalidConfigOption)
}

func selectOffersValue(options sdk.SessionConfigSelectOptions, value sdk.SessionConfigValueId) bool {
	if options.Ungrouped == nil {
		return false
	}
	for _, opt := range *options.Ungrouped {
		if opt.Value == value {
			return true
		}
	}
	return false
}

// configOptionStore records config option and legacy mode selections made
// before the session host exists. set validates each selection against the
// pre-host option list and records it; applyPending replays the recorded
// selections against the built host in first-set order. mu guards the pending
// selections and their replay order; no blocking call runs under it.
type configOptionStore struct {
	preConfig config.Config

	mu      sync.Mutex
	loaded  map[sdk.SessionConfigId]sdk.SessionConfigValueId
	pending map[sdk.SessionConfigId]sdk.SessionConfigValueId
	order   []sdk.SessionConfigId
}

// newConfigOptionStore returns a store that validates pre-host selections
// against preConfig. Wiring creates one per session descriptor.
func newConfigOptionStore(preConfig config.Config) *configOptionStore {
	return &configOptionStore{
		preConfig: preConfig,
		pending:   make(map[sdk.SessionConfigId]sdk.SessionConfigValueId),
	}
}

// options returns the pre-host option list with pending selections shown as
// current values. Wiring returns it from new and load responses.
func (s *configOptionStore) options() []sdk.SessionConfigOption {
	s.mu.Lock()
	defer s.mu.Unlock()
	return buildPreHostConfigOptions(s.preConfig, s.shownLocked())
}

// shownLocked returns the pre-host current values: values persisted on a loaded
// session record with pending selections layered over them.
func (s *configOptionStore) shownLocked() map[sdk.SessionConfigId]sdk.SessionConfigValueId {
	if len(s.loaded) == 0 {
		return s.pending
	}
	shown := make(map[sdk.SessionConfigId]sdk.SessionConfigValueId, len(s.loaded)+len(s.pending))
	for id, value := range s.loaded {
		shown[id] = value
	}
	for id, value := range s.pending {
		shown[id] = value
	}
	return shown
}

// seedLoaded records the persisted mode and model a loaded session carries so
// the session/load response shows them before the host exists. Values the
// pre-host option list does not offer are ignored, and seeded values are
// display state only: they are not replayed as pending selections.
func (s *configOptionStore) seedLoaded(values map[sdk.SessionConfigId]sdk.SessionConfigValueId) {
	s.mu.Lock()
	defer s.mu.Unlock()
	offered := buildPreHostConfigOptions(s.preConfig, s.shownLocked())
	for id, value := range values {
		if value == "" || validateConfigOption(offered, id, value) != nil {
			continue
		}
		if s.loaded == nil {
			s.loaded = make(map[sdk.SessionConfigId]sdk.SessionConfigValueId)
		}
		s.loaded[id] = value
	}
}

// pendingCount reports how many pre-host selections are waiting for the host.
func (s *configOptionStore) pendingCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

// set validates one selection against the pre-host option list, records it as
// pending, and returns the updated list. Re-selecting an option keeps its
// original replay position. Wiring calls it from set_config_option and
// set_mode before the host exists.
func (s *configOptionStore) set(id sdk.SessionConfigId, value sdk.SessionConfigValueId) ([]sdk.SessionConfigOption, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := validateConfigOption(buildPreHostConfigOptions(s.preConfig, s.shownLocked()), id, value); err != nil {
		return nil, err
	}
	if _, seen := s.pending[id]; !seen {
		s.order = append(s.order, id)
	}
	s.pending[id] = value
	return buildPreHostConfigOptions(s.preConfig, s.shownLocked()), nil
}

// applyPending replays the recorded selections against the built host in
// first-set order. A selection the host no longer offers is dropped and its id
// returned so the caller can report it. A failed switch leaves that selection
// and every later one pending for a retry. Wiring calls it once after
// publishing the host build.
func (s *configOptionStore) applyPending(ctx context.Context, host configOptionHost) ([]sdk.SessionConfigOption, []sdk.SessionConfigId, error) {
	sess, err := configOptionSession(host)
	if err != nil {
		return nil, nil, err
	}
	options := buildHostConfigOptions(host)
	var dropped []sdk.SessionConfigId
	for {
		id, value, ok := s.popPending()
		if !ok {
			return options, dropped, nil
		}
		if validateConfigOption(options, id, value) != nil {
			dropped = append(dropped, id)
			continue
		}
		options, err = applyConfigOptionAction(ctx, host, sess, options, id, value)
		if err != nil {
			s.restorePending(id, value)
			return nil, dropped, err
		}
	}
}

// popPending removes and returns the first pending selection.
func (s *configOptionStore) popPending() (sdk.SessionConfigId, sdk.SessionConfigValueId, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.order) == 0 {
		return "", "", false
	}
	id := s.order[0]
	s.order = s.order[1:]
	value := s.pending[id]
	delete(s.pending, id)
	return id, value, true
}

// restorePending returns a selection popped by applyPending to the front of the
// replay order after a failed switch. A newer selection recorded for the same
// id meanwhile stays as recorded.
func (s *configOptionStore) restorePending(id sdk.SessionConfigId, value sdk.SessionConfigValueId) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.pending[id]; exists {
		return
	}
	s.pending[id] = value
	s.order = append([]sdk.SessionConfigId{id}, s.order...)
}

// applyOption validates and applies one selection against the live host and
// returns the refreshed host option list. Wiring calls it from
// set_config_option and set_mode after the host exists.
func applyOption(ctx context.Context, host configOptionHost, id sdk.SessionConfigId, value sdk.SessionConfigValueId) ([]sdk.SessionConfigOption, error) {
	sess, err := configOptionSession(host)
	if err != nil {
		return nil, err
	}
	options := buildHostConfigOptions(host)
	return applyConfigOptionAction(ctx, host, sess, options, id, value)
}

// applyConfigOptionAction validates selection id/value against options, issues
// the interactive action that applies it, and returns the refreshed list.
func applyConfigOptionAction(ctx context.Context, host configOptionHost, sess *interactive.Session, options []sdk.SessionConfigOption, id sdk.SessionConfigId, value sdk.SessionConfigValueId) ([]sdk.SessionConfigOption, error) {
	if err := validateConfigOption(options, id, value); err != nil {
		return nil, err
	}
	action, err := configOptionAction(sess, id, value)
	if err != nil {
		return nil, err
	}
	if err := sess.Handle(ctx, action); err != nil {
		return nil, fmt.Errorf("apply config option %q: %w", id, err)
	}
	return buildHostConfigOptions(host), nil
}

// configOptionAction maps one validated selection to the interactive action
// that applies it.
func configOptionAction(sess *interactive.Session, id sdk.SessionConfigId, value sdk.SessionConfigValueId) (interactive.Action, error) {
	switch id {
	case configOptionMode:
		return interactive.SwitchMode{Mode: config.ExecutionMode(value)}, nil
	case configOptionModel:
		return interactive.SwitchModel{Name: string(value)}, nil
	case configOptionThoughtLevel:
		name := currentModelRef(sess)
		if name == "" {
			return nil, fmt.Errorf("config option %q: %w", id, errNoActiveModel)
		}
		return interactive.SwitchModel{Name: name, Reasoning: reasoningOverrideFor(value)}, nil
	case configOptionProfile:
		return interactive.SwitchProfile{Name: string(value)}, nil
	case configOptionOrchestration:
		return interactive.SwitchOrchestrationLevel{Level: config.OrchestrationLevel(value)}, nil
	default:
		return nil, fmt.Errorf("config option %q: unknown: %w", id, errInvalidConfigOption)
	}
}

// reasoningOverrideFor converts a thought_level value into the reasoning
// override SwitchModel carries. The default sentinel clears any configured
// effort, matching the TUI reasoning picker.
func reasoningOverrideFor(value sdk.SessionConfigValueId) *provider.ReasoningOverride {
	if value == configOptionDefaultValue {
		return &provider.ReasoningOverride{Kind: provider.ReasoningOverrideProviderDefault}
	}
	return &provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: string(value)}
}

func configOptionSession(host configOptionHost) (*interactive.Session, error) {
	if host == nil {
		return nil, errSessionRuntimeUnavailable
	}
	sess := host.Session()
	if sess == nil {
		return nil, errSessionRuntimeUnavailable
	}
	return sess, nil
}

// currentModeValue returns the selected mode id from a config option list so
// wiring can emit current_mode_update or build the legacy modes state.
func currentModeValue(options []sdk.SessionConfigOption) (sdk.SessionModeId, bool) {
	for _, opt := range options {
		if opt.Select != nil && opt.Select.Id == configOptionMode {
			return sdk.SessionModeId(opt.Select.CurrentValue), true
		}
	}
	return "", false
}

// sessionModesState builds the legacy modes state new and load responses carry
// from the current mode id.
func sessionModesState(current sdk.SessionModeId) *sdk.SessionModeState {
	if current != sdk.SessionModeId(config.ExecutionModePlan) {
		current = sdk.SessionModeId(config.ExecutionModeBuild)
	}
	return &sdk.SessionModeState{
		CurrentModeId: current,
		AvailableModes: []sdk.SessionMode{
			{Id: sdk.SessionModeId(config.ExecutionModePlan), Name: "Plan"},
			{Id: sdk.SessionModeId(config.ExecutionModeBuild), Name: "Build"},
		},
	}
}
