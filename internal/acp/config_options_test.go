package acp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
)

func configOptionTestConfig(modify func(*config.Config)) config.Config {
	cfg := config.Config{
		Modes:    config.ModesConfig{Default: config.ExecutionModeBuild},
		SubAgent: config.SubAgentConfig{OrchestrationLevel: config.OrchestrationLevelStandard},
		Providers: map[string]config.ProviderConfig{
			"test": {Type: config.ProviderTypeOpenAI},
		},
		Models: config.ModelsConfig{
			Definitions: map[string]config.ModelConfig{
				"fast": {Provider: "test", ID: "fast-id"},
				"slow": {Provider: "test", ID: "slow-id"},
			},
			Profiles: map[string]config.ModelProfile{
				"default": {DefaultModel: "fast"},
				"work":    {DefaultModel: "slow"},
			},
			Effective: config.EffectiveModelAssignments{
				ProfileName:             "default",
				DefaultModel:            "fast",
				ActiveOrchestratorModel: "fast",
			},
		},
	}
	if modify != nil {
		modify(&cfg)
	}
	return cfg
}

func newConfigOptionTestSession(t *testing.T, cfg config.Config, mutate func(*interactive.Dependencies)) *interactive.Session {
	t.Helper()
	deps := interactive.Dependencies{Config: cfg, WorkDir: t.TempDir()}
	if mutate != nil {
		mutate(&deps)
	}
	sess, err := interactive.NewSession(deps)
	if err != nil {
		t.Fatalf("new session: %v", err)
	}
	t.Cleanup(func() { sess.Close(context.Background()) })
	return sess
}

// configOptionTestHost is a configOptionHost over a scripted interactive
// session with fixed model choices and resolved models.
type configOptionTestHost struct {
	session  *interactive.Session
	choices  []modelcatalog.ModelChoice
	resolved map[string]provider.ResolvedModel
}

func (h *configOptionTestHost) Session() *interactive.Session { return h.session }

func (h *configOptionTestHost) ModelChoices() []modelcatalog.ModelChoice { return h.choices }

func (h *configOptionTestHost) ResolveModel(alias string) (provider.ResolvedModel, error) {
	model, ok := h.resolved[alias]
	if !ok {
		return provider.ResolvedModel{}, fmt.Errorf("resolve model %q: not scripted", alias)
	}
	return model, nil
}

func configOptionTestChoices() []modelcatalog.ModelChoice {
	return []modelcatalog.ModelChoice{
		{Ref: "fast", Display: "test/fast", Current: true},
		{Ref: "slow", Display: "test/slow"},
	}
}

func configOptionTestResolved() map[string]provider.ResolvedModel {
	return map[string]provider.ResolvedModel{
		"fast": {Alias: "fast", Reasoning: provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "high"}}},
		"slow": {Alias: "slow", Reasoning: provider.ReasoningCapabilities{SupportedEfforts: []string{"low", "high"}}},
	}
}

func configOptionSelectByID(options []sdk.SessionConfigOption, id sdk.SessionConfigId) *sdk.SessionConfigOptionSelect {
	for _, opt := range options {
		if opt.Select != nil && opt.Select.Id == id {
			return opt.Select
		}
	}
	return nil
}

func configOptionIDs(options []sdk.SessionConfigOption) []sdk.SessionConfigId {
	ids := make([]sdk.SessionConfigId, 0, len(options))
	for _, opt := range options {
		if opt.Select != nil {
			ids = append(ids, opt.Select.Id)
		}
	}
	return ids
}

func configOptionValueIDs(options sdk.SessionConfigSelectOptions) []sdk.SessionConfigValueId {
	if options.Ungrouped == nil {
		return nil
	}
	values := make([]sdk.SessionConfigValueId, 0, len(*options.Ungrouped))
	for _, opt := range *options.Ungrouped {
		values = append(values, opt.Value)
	}
	return values
}

func assertConfigOptionIDs(t *testing.T, options []sdk.SessionConfigOption, want ...sdk.SessionConfigId) {
	t.Helper()
	if got := configOptionIDs(options); !slices.Equal(got, want) {
		t.Errorf("config option ids = %v, want %v", got, want)
	}
}

func assertConfigOptionCurrent(t *testing.T, options []sdk.SessionConfigOption, id sdk.SessionConfigId, want sdk.SessionConfigValueId) {
	t.Helper()
	selectOption := configOptionSelectByID(options, id)
	if selectOption == nil {
		t.Fatalf("config option %q missing from %v", id, configOptionIDs(options))
	}
	if selectOption.CurrentValue != want {
		t.Errorf("config option %q current = %q, want %q", id, selectOption.CurrentValue, want)
	}
}

func assertConfigOptionValues(t *testing.T, options []sdk.SessionConfigOption, id sdk.SessionConfigId, want ...sdk.SessionConfigValueId) {
	t.Helper()
	selectOption := configOptionSelectByID(options, id)
	if selectOption == nil {
		t.Fatalf("config option %q missing from %v", id, configOptionIDs(options))
	}
	if got := configOptionValueIDs(selectOption.Options); !slices.Equal(got, want) {
		t.Errorf("config option %q values = %v, want %v", id, got, want)
	}
}

func TestBuildPreHostConfigOptions(t *testing.T) {
	build := sdk.SessionConfigValueId(config.ExecutionModeBuild)
	cases := []struct {
		name        string
		modify      func(*config.Config)
		pending     map[sdk.SessionConfigId]sdk.SessionConfigValueId
		wantIDs     []sdk.SessionConfigId
		wantCurrent map[sdk.SessionConfigId]sdk.SessionConfigValueId
	}{
		{
			name:    "configured options",
			wantIDs: []sdk.SessionConfigId{configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration},
			wantCurrent: map[sdk.SessionConfigId]sdk.SessionConfigValueId{
				configOptionMode:          build,
				configOptionModel:         "fast",
				configOptionProfile:       "default",
				configOptionOrchestration: sdk.SessionConfigValueId(config.OrchestrationLevelStandard),
			},
		},
		{
			name: "omits profile without profiles",
			modify: func(cfg *config.Config) {
				cfg.Models.Profiles = nil
				cfg.Models.Effective.ProfileName = ""
			},
			wantIDs: []sdk.SessionConfigId{configOptionMode, configOptionModel, configOptionOrchestration},
		},
		{
			name: "falls back to build mode and default model",
			modify: func(cfg *config.Config) {
				cfg.Modes.Default = ""
				cfg.Models.Effective.ActiveOrchestratorModel = ""
			},
			wantIDs: []sdk.SessionConfigId{configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration},
			wantCurrent: map[sdk.SessionConfigId]sdk.SessionConfigValueId{
				configOptionMode:  build,
				configOptionModel: "fast",
			},
		},
		{
			name: "plan mode and low orchestration",
			modify: func(cfg *config.Config) {
				cfg.Modes.Default = config.ExecutionModePlan
				cfg.SubAgent.OrchestrationLevel = config.OrchestrationLevelLow
			},
			wantIDs: []sdk.SessionConfigId{configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration},
			wantCurrent: map[sdk.SessionConfigId]sdk.SessionConfigValueId{
				configOptionMode:          sdk.SessionConfigValueId(config.ExecutionModePlan),
				configOptionOrchestration: sdk.SessionConfigValueId(config.OrchestrationLevelLow),
			},
		},
		{
			name: "pending selections override current values",
			pending: map[sdk.SessionConfigId]sdk.SessionConfigValueId{
				configOptionMode:          sdk.SessionConfigValueId(config.ExecutionModePlan),
				configOptionModel:         "slow",
				configOptionOrchestration: sdk.SessionConfigValueId(config.OrchestrationLevelLow),
			},
			wantIDs: []sdk.SessionConfigId{configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration},
			wantCurrent: map[sdk.SessionConfigId]sdk.SessionConfigValueId{
				configOptionMode:          sdk.SessionConfigValueId(config.ExecutionModePlan),
				configOptionModel:         "slow",
				configOptionProfile:       "default",
				configOptionOrchestration: sdk.SessionConfigValueId(config.OrchestrationLevelLow),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			options := buildPreHostConfigOptions(configOptionTestConfig(tc.modify), tc.pending)
			assertConfigOptionIDs(t, options, tc.wantIDs...)
			for id, want := range tc.wantCurrent {
				assertConfigOptionCurrent(t, options, id, want)
			}
			if configOptionSelectByID(options, configOptionThoughtLevel) != nil {
				t.Error("pre-host options must not offer thought_level")
			}
			for i, opt := range options {
				if err := opt.Validate(); err != nil {
					t.Errorf("options[%d] validate: %v", i, err)
				}
			}
		})
	}
}

func TestPreHostConfigOptionShape(t *testing.T) {
	options := buildPreHostConfigOptions(configOptionTestConfig(nil), nil)
	cases := []struct {
		id       sdk.SessionConfigId
		category sdk.SessionConfigOptionCategory
		name     string
		values   []sdk.SessionConfigValueId
	}{
		{
			id:       configOptionMode,
			category: sdk.SessionConfigOptionCategoryMode,
			name:     "Mode",
			values:   []sdk.SessionConfigValueId{sdk.SessionConfigValueId(config.ExecutionModePlan), sdk.SessionConfigValueId(config.ExecutionModeBuild)},
		},
		{
			id:       configOptionModel,
			category: sdk.SessionConfigOptionCategoryModel,
			name:     "Model",
			values:   []sdk.SessionConfigValueId{"fast", "slow"},
		},
		{
			id:       configOptionProfile,
			category: configOptionCategoryProfile,
			name:     "Profile",
			values:   []sdk.SessionConfigValueId{"default", "work"},
		},
		{
			id:       configOptionOrchestration,
			category: configOptionCategoryOrchestration,
			name:     "Orchestration",
			values:   []sdk.SessionConfigValueId{sdk.SessionConfigValueId(config.OrchestrationLevelStandard), sdk.SessionConfigValueId(config.OrchestrationLevelLow)},
		},
	}
	for _, tc := range cases {
		selectOption := configOptionSelectByID(options, tc.id)
		if selectOption == nil {
			t.Fatalf("config option %q missing", tc.id)
		}
		if selectOption.Category == nil || *selectOption.Category != tc.category {
			t.Errorf("config option %q category = %v, want %q", tc.id, selectOption.Category, tc.category)
		}
		if selectOption.Name != tc.name {
			t.Errorf("config option %q name = %q, want %q", tc.id, selectOption.Name, tc.name)
		}
		if got := configOptionValueIDs(selectOption.Options); !slices.Equal(got, tc.values) {
			t.Errorf("config option %q values = %v, want %v", tc.id, got, tc.values)
		}
	}
	profileOptions := configOptionSelectByID(options, configOptionProfile).Options.Ungrouped
	if got := (*profileOptions)[1].Name; got != "work" {
		t.Errorf("profile option name = %q, want work", got)
	}
}

func TestBuildHostConfigOptions(t *testing.T) {
	t.Run("live options", func(t *testing.T) {
		cfg := configOptionTestConfig(nil)
		sess := newConfigOptionTestSession(t, cfg, nil)
		host := &configOptionTestHost{session: sess, choices: configOptionTestChoices(), resolved: configOptionTestResolved()}
		options := buildHostConfigOptions(host)
		assertConfigOptionIDs(t, options, configOptionMode, configOptionModel, configOptionThoughtLevel, configOptionProfile, configOptionOrchestration)
		assertConfigOptionCurrent(t, options, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModeBuild))
		assertConfigOptionCurrent(t, options, configOptionModel, "fast")
		assertConfigOptionCurrent(t, options, configOptionThoughtLevel, configOptionDefaultValue)
		assertConfigOptionCurrent(t, options, configOptionProfile, "default")
		assertConfigOptionCurrent(t, options, configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelStandard))
		assertConfigOptionValues(t, options, configOptionModel, "fast", "slow")
		assertConfigOptionValues(t, options, configOptionThoughtLevel, configOptionDefaultValue, "low", "high")
		model := configOptionSelectByID(options, configOptionModel)
		if got := (*model.Options.Ungrouped)[0].Name; got != "test/fast" {
			t.Errorf("model option name = %q, want test/fast", got)
		}
		for i, opt := range options {
			if err := opt.Validate(); err != nil {
				t.Errorf("options[%d] validate: %v", i, err)
			}
		}
	})
	t.Run("reflects session switches", func(t *testing.T) {
		cfg := configOptionTestConfig(nil)
		sess := newConfigOptionTestSession(t, cfg, nil)
		host := &configOptionTestHost{session: sess, choices: configOptionTestChoices(), resolved: configOptionTestResolved()}
		ctx := context.Background()
		effort := provider.ReasoningOverride{Kind: provider.ReasoningOverrideEffort, Effort: "high"}
		actions := []interactive.Action{
			interactive.SwitchMode{Mode: config.ExecutionModePlan},
			interactive.SwitchModel{Name: "slow", Reasoning: &effort},
			interactive.SwitchProfile{Name: "work"},
			interactive.SwitchOrchestrationLevel{Level: config.OrchestrationLevelLow},
		}
		for _, action := range actions {
			if err := sess.Handle(ctx, action); err != nil {
				t.Fatalf("handle %T: %v", action, err)
			}
		}
		options := buildHostConfigOptions(host)
		assertConfigOptionCurrent(t, options, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))
		assertConfigOptionCurrent(t, options, configOptionModel, "slow")
		assertConfigOptionCurrent(t, options, configOptionThoughtLevel, "high")
		assertConfigOptionCurrent(t, options, configOptionProfile, "work")
		assertConfigOptionCurrent(t, options, configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow))
	})
	t.Run("omits thought_level without efforts", func(t *testing.T) {
		cfg := configOptionTestConfig(nil)
		sess := newConfigOptionTestSession(t, cfg, nil)
		host := &configOptionTestHost{
			session:  sess,
			choices:  configOptionTestChoices(),
			resolved: map[string]provider.ResolvedModel{"fast": {Alias: "fast"}},
		}
		options := buildHostConfigOptions(host)
		assertConfigOptionIDs(t, options, configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration)
	})
	t.Run("omits thought_level when resolution fails", func(t *testing.T) {
		cfg := configOptionTestConfig(nil)
		sess := newConfigOptionTestSession(t, cfg, nil)
		host := &configOptionTestHost{session: sess, choices: configOptionTestChoices()}
		options := buildHostConfigOptions(host)
		assertConfigOptionIDs(t, options, configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration)
	})
	t.Run("omits profile without profiles", func(t *testing.T) {
		cfg := configOptionTestConfig(func(cfg *config.Config) {
			cfg.Models.Profiles = nil
			cfg.Models.Effective.ProfileName = ""
		})
		sess := newConfigOptionTestSession(t, cfg, nil)
		host := &configOptionTestHost{session: sess, choices: configOptionTestChoices(), resolved: configOptionTestResolved()}
		options := buildHostConfigOptions(host)
		assertConfigOptionIDs(t, options, configOptionMode, configOptionModel, configOptionThoughtLevel, configOptionOrchestration)
	})
	t.Run("nil session yields no options", func(t *testing.T) {
		if options := buildHostConfigOptions(&configOptionTestHost{}); options != nil {
			t.Errorf("options = %v, want nil", options)
		}
	})
}

func TestValidateConfigOption(t *testing.T) {
	options := buildPreHostConfigOptions(configOptionTestConfig(nil), nil)
	cases := []struct {
		name    string
		id      sdk.SessionConfigId
		value   sdk.SessionConfigValueId
		wantErr bool
	}{
		{name: "valid mode", id: configOptionMode, value: sdk.SessionConfigValueId(config.ExecutionModePlan)},
		{name: "valid model", id: configOptionModel, value: "slow"},
		{name: "valid profile", id: configOptionProfile, value: "work"},
		{name: "valid orchestration", id: configOptionOrchestration, value: sdk.SessionConfigValueId(config.OrchestrationLevelLow)},
		{name: "unknown id", id: sdk.SessionConfigId("bogus"), value: "plan", wantErr: true},
		{name: "option not offered before host", id: configOptionThoughtLevel, value: configOptionDefaultValue, wantErr: true},
		{name: "unknown value", id: configOptionMode, value: "yolo", wantErr: true},
		{name: "value of another option", id: configOptionMode, value: "slow", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateConfigOption(options, tc.id, tc.value)
			if tc.wantErr {
				if !errors.Is(err, errInvalidConfigOption) {
					t.Fatalf("validateConfigOption(%q, %q) error = %v, want errInvalidConfigOption", tc.id, tc.value, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("validateConfigOption(%q, %q) = %v, want nil", tc.id, tc.value, err)
			}
		})
	}
}

func TestConfigOptionStoreSet(t *testing.T) {
	cfg := configOptionTestConfig(nil)
	store := newConfigOptionStore(cfg)
	assertConfigOptionCurrent(t, store.options(), configOptionMode, sdk.SessionConfigValueId(config.ExecutionModeBuild))

	options, err := store.set(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))
	if err != nil {
		t.Fatalf("set mode: %v", err)
	}
	assertConfigOptionCurrent(t, options, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))

	if _, err := store.set(configOptionModel, "slow"); err != nil {
		t.Fatalf("set model: %v", err)
	}
	if _, err := store.set(configOptionProfile, "work"); err != nil {
		t.Fatalf("set profile: %v", err)
	}
	options, err = store.set(configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow))
	if err != nil {
		t.Fatalf("set orchestration: %v", err)
	}
	assertConfigOptionCurrent(t, options, configOptionModel, "slow")
	assertConfigOptionCurrent(t, options, configOptionProfile, "work")
	assertConfigOptionCurrent(t, options, configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow))

	options, err = store.set(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModeBuild))
	if err != nil {
		t.Fatalf("reset mode: %v", err)
	}
	assertConfigOptionCurrent(t, options, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModeBuild))
	wantOrder := []sdk.SessionConfigId{configOptionMode, configOptionModel, configOptionProfile, configOptionOrchestration}
	if !slices.Equal(store.order, wantOrder) {
		t.Errorf("pending replay order = %v, want %v", store.order, wantOrder)
	}
}

func TestConfigOptionStoreSetRejectsInvalid(t *testing.T) {
	store := newConfigOptionStore(configOptionTestConfig(nil))
	if _, err := store.set(configOptionModel, "slow"); err != nil {
		t.Fatalf("set model: %v", err)
	}
	cases := []struct {
		name  string
		id    sdk.SessionConfigId
		value sdk.SessionConfigValueId
	}{
		{name: "unknown id", id: sdk.SessionConfigId("bogus"), value: "value"},
		{name: "thought_level before host", id: configOptionThoughtLevel, value: configOptionDefaultValue},
		{name: "unknown value", id: configOptionMode, value: "yolo"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			options, err := store.set(tc.id, tc.value)
			if !errors.Is(err, errInvalidConfigOption) {
				t.Fatalf("set(%q, %q) error = %v, want errInvalidConfigOption", tc.id, tc.value, err)
			}
			if options != nil {
				t.Errorf("set(%q, %q) options = %v, want nil on error", tc.id, tc.value, options)
			}
		})
	}
	options := store.options()
	assertConfigOptionCurrent(t, options, configOptionModel, "slow")
	assertConfigOptionCurrent(t, options, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModeBuild))
}

func TestConfigOptionStoreConcurrentAccess(t *testing.T) {
	store := newConfigOptionStore(configOptionTestConfig(nil))
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 50 {
				var err error
				if i%2 == 0 {
					_, err = store.set(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))
				} else {
					_, err = store.set(configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow))
				}
				if err != nil {
					t.Errorf("set concurrent option: %v", err)
				}
				_ = store.options()
			}
		}()
	}
	wg.Wait()
	if _, err := store.set(configOptionModel, "slow"); err != nil {
		t.Fatalf("set model after concurrent writes: %v", err)
	}
}

func TestConfigOptionStoreApplyPending(t *testing.T) {
	t.Run("applies every pending selection", func(t *testing.T) {
		cfg := configOptionTestConfig(nil)
		store := newConfigOptionStore(cfg)
		for _, selection := range []struct {
			id    sdk.SessionConfigId
			value sdk.SessionConfigValueId
		}{
			{configOptionModel, "slow"},
			{configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan)},
			{configOptionProfile, "work"},
			{configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow)},
		} {
			if _, err := store.set(selection.id, selection.value); err != nil {
				t.Fatalf("set %q: %v", selection.id, err)
			}
		}
		sess := newConfigOptionTestSession(t, cfg, nil)
		host := &configOptionTestHost{session: sess, choices: configOptionTestChoices(), resolved: configOptionTestResolved()}
		options, dropped, err := store.applyPending(context.Background(), host)
		if err != nil {
			t.Fatalf("apply pending: %v", err)
		}
		if len(dropped) != 0 {
			t.Errorf("dropped = %v, want none", dropped)
		}
		if got := sess.Mode(); got != config.ExecutionModePlan {
			t.Errorf("session mode = %q, want plan", got)
		}
		if got := sess.CurrentModelAlias(); got != "slow" {
			t.Errorf("session model = %q, want slow", got)
		}
		if got := sess.CurrentEffective().ProfileName; got != "work" {
			t.Errorf("session profile = %q, want work", got)
		}
		if got := sess.OrchestrationLevel(); got != config.OrchestrationLevelLow {
			t.Errorf("session orchestration = %q, want low", got)
		}
		assertConfigOptionIDs(t, options, configOptionMode, configOptionModel, configOptionThoughtLevel, configOptionProfile, configOptionOrchestration)
		assertConfigOptionCurrent(t, options, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))
		assertConfigOptionCurrent(t, options, configOptionModel, "slow")
		assertConfigOptionCurrent(t, options, configOptionThoughtLevel, configOptionDefaultValue)
		assertConfigOptionCurrent(t, options, configOptionProfile, "work")
		assertConfigOptionCurrent(t, options, configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow))
		if len(store.order) != 0 || len(store.pending) != 0 {
			t.Errorf("pending selections not drained: order=%v pending=%v", store.order, store.pending)
		}
	})
	t.Run("applies in first-set order", func(t *testing.T) {
		cfg := configOptionTestConfig(nil)
		store := newConfigOptionStore(cfg)
		recorder := &configOptionEventRecorder{}
		sess := newConfigOptionTestSession(t, cfg, func(deps *interactive.Dependencies) {
			deps.BaseEvents = output.SinkFunc(func(event output.Event) {
				switch event.Type {
				case output.EventTypeModeChanged:
					recorder.record("mode")
				case output.EventTypeOrchestrationLevelChanged:
					recorder.record("orchestration")
				}
			})
			deps.OnEffectiveAssignmentsChanged = func(config.EffectiveModelAssignments) { recorder.record("effective") }
			deps.RecordModelSwitch = func(_, _ string) error {
				recorder.record("model")
				return nil
			}
		})
		host := &configOptionTestHost{session: sess, choices: configOptionTestChoices(), resolved: configOptionTestResolved()}
		if _, err := store.set(configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow)); err != nil {
			t.Fatalf("set orchestration: %v", err)
		}
		if _, err := store.set(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan)); err != nil {
			t.Fatalf("set mode: %v", err)
		}
		if _, err := store.set(configOptionModel, "slow"); err != nil {
			t.Fatalf("set model: %v", err)
		}
		if _, _, err := store.applyPending(context.Background(), host); err != nil {
			t.Fatalf("apply pending: %v", err)
		}
		want := []string{"orchestration", "mode", "effective", "model"}
		if got := recorder.snapshot(); !slices.Equal(got, want) {
			t.Errorf("applied sequence = %v, want %v", got, want)
		}
	})
	t.Run("drops selections the host no longer offers", func(t *testing.T) {
		cfg := configOptionTestConfig(func(cfg *config.Config) {
			cfg.Models.Definitions["ghost"] = config.ModelConfig{Provider: "test", ID: "ghost-id"}
		})
		store := newConfigOptionStore(cfg)
		if _, err := store.set(configOptionModel, "ghost"); err != nil {
			t.Fatalf("set model: %v", err)
		}
		if _, err := store.set(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan)); err != nil {
			t.Fatalf("set mode: %v", err)
		}
		sess := newConfigOptionTestSession(t, cfg, nil)
		host := &configOptionTestHost{session: sess, choices: configOptionTestChoices(), resolved: configOptionTestResolved()}
		options, dropped, err := store.applyPending(context.Background(), host)
		if err != nil {
			t.Fatalf("apply pending: %v", err)
		}
		if want := []sdk.SessionConfigId{configOptionModel}; !slices.Equal(dropped, want) {
			t.Errorf("dropped = %v, want %v", dropped, want)
		}
		if got := sess.Mode(); got != config.ExecutionModePlan {
			t.Errorf("session mode = %q, want plan", got)
		}
		if got := sess.CurrentModelAlias(); got != "fast" {
			t.Errorf("session model = %q, want fast", got)
		}
		assertConfigOptionCurrent(t, options, configOptionModel, "fast")
		if len(store.order) != 0 {
			t.Errorf("pending order = %v, want empty", store.order)
		}
	})
	t.Run("keeps pending after a failed switch", func(t *testing.T) {
		store := newConfigOptionStore(configOptionTestConfig(nil))
		if _, err := store.set(configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan)); err != nil {
			t.Fatalf("set mode: %v", err)
		}
		if _, err := store.set(configOptionProfile, "work"); err != nil {
			t.Fatalf("set profile: %v", err)
		}
		hostCfg := configOptionTestConfig(func(cfg *config.Config) {
			cfg.Models.Profiles["work"] = config.ModelProfile{}
		})
		sess := newConfigOptionTestSession(t, hostCfg, nil)
		host := &configOptionTestHost{session: sess, choices: configOptionTestChoices(), resolved: configOptionTestResolved()}
		if _, _, err := store.applyPending(context.Background(), host); err == nil {
			t.Fatal("apply pending = nil error, want switch failure")
		}
		if got := sess.Mode(); got != config.ExecutionModePlan {
			t.Errorf("session mode = %q, want plan", got)
		}
		if want := []sdk.SessionConfigId{configOptionProfile}; !slices.Equal(store.order, want) {
			t.Errorf("pending order = %v, want %v", store.order, want)
		}
		if got := store.pending[configOptionProfile]; got != "work" {
			t.Errorf("pending profile = %q, want work", got)
		}
	})
	t.Run("reports an unavailable session", func(t *testing.T) {
		store := newConfigOptionStore(configOptionTestConfig(nil))
		if _, err := store.set(configOptionModel, "slow"); err != nil {
			t.Fatalf("set model: %v", err)
		}
		if _, _, err := store.applyPending(context.Background(), &configOptionTestHost{}); !errors.Is(err, errSessionRuntimeUnavailable) {
			t.Fatalf("apply pending error = %v, want errSessionRuntimeUnavailable", err)
		}
		if want := []sdk.SessionConfigId{configOptionModel}; !slices.Equal(store.order, want) {
			t.Errorf("pending order = %v, want %v", store.order, want)
		}
	})
}

func TestLogPendingConfigOptionsReportsDroppedSelection(t *testing.T) {
	var logs bytes.Buffer
	proto := &sessionProtocol{logger: slog.New(slog.NewTextHandler(&logs, nil))}
	logPendingConfigOptions(proto, "sess-1", []sdk.SessionConfigId{configOptionModel}, nil)
	out := logs.String()
	if !strings.Contains(out, "acp dropped pending config options") {
		t.Errorf("log output = %q, want dropped pending config options report", out)
	}
	if !strings.Contains(out, string(configOptionModel)) {
		t.Errorf("log output = %q, want dropped option %q", out, configOptionModel)
	}
}

func TestApplyConfigOptionToHost(t *testing.T) {
	ctx := context.Background()
	newHost := func(t *testing.T) (*interactive.Session, *configOptionTestHost) {
		t.Helper()
		sess := newConfigOptionTestSession(t, configOptionTestConfig(nil), nil)
		return sess, &configOptionTestHost{session: sess, choices: configOptionTestChoices(), resolved: configOptionTestResolved()}
	}
	t.Run("mode", func(t *testing.T) {
		sess, host := newHost(t)
		options, err := applyOption(ctx, host, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))
		if err != nil {
			t.Fatalf("apply mode: %v", err)
		}
		if got := sess.Mode(); got != config.ExecutionModePlan {
			t.Errorf("session mode = %q, want plan", got)
		}
		assertConfigOptionCurrent(t, options, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))
	})
	t.Run("model", func(t *testing.T) {
		sess, host := newHost(t)
		options, err := applyOption(ctx, host, configOptionModel, "slow")
		if err != nil {
			t.Fatalf("apply model: %v", err)
		}
		if got := sess.CurrentModelAlias(); got != "slow" {
			t.Errorf("session model = %q, want slow", got)
		}
		assertConfigOptionCurrent(t, options, configOptionModel, "slow")
		assertConfigOptionCurrent(t, options, configOptionThoughtLevel, configOptionDefaultValue)
	})
	t.Run("thought_level effort then default", func(t *testing.T) {
		sess, host := newHost(t)
		options, err := applyOption(ctx, host, configOptionThoughtLevel, "high")
		if err != nil {
			t.Fatalf("apply thought level: %v", err)
		}
		if got := sess.CurrentReasoningOverride(); got.Kind != provider.ReasoningOverrideEffort || got.Effort != "high" {
			t.Errorf("reasoning override = %+v, want effort high", got)
		}
		assertConfigOptionCurrent(t, options, configOptionThoughtLevel, "high")
		options, err = applyOption(ctx, host, configOptionThoughtLevel, configOptionDefaultValue)
		if err != nil {
			t.Fatalf("clear thought level: %v", err)
		}
		if got := sess.CurrentReasoningOverride(); got.Kind != provider.ReasoningOverrideProviderDefault {
			t.Errorf("reasoning override = %+v, want provider default", got)
		}
		assertConfigOptionCurrent(t, options, configOptionThoughtLevel, configOptionDefaultValue)
		if got := sess.CurrentModelAlias(); got != "fast" {
			t.Errorf("session model = %q, want fast", got)
		}
	})
	t.Run("profile", func(t *testing.T) {
		sess, host := newHost(t)
		options, err := applyOption(ctx, host, configOptionProfile, "work")
		if err != nil {
			t.Fatalf("apply profile: %v", err)
		}
		if got := sess.CurrentEffective().ProfileName; got != "work" {
			t.Errorf("session profile = %q, want work", got)
		}
		assertConfigOptionCurrent(t, options, configOptionProfile, "work")
	})
	t.Run("orchestration", func(t *testing.T) {
		sess, host := newHost(t)
		options, err := applyOption(ctx, host, configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow))
		if err != nil {
			t.Fatalf("apply orchestration: %v", err)
		}
		if got := sess.OrchestrationLevel(); got != config.OrchestrationLevelLow {
			t.Errorf("session orchestration = %q, want low", got)
		}
		assertConfigOptionCurrent(t, options, configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelLow))
	})
	t.Run("rejects unknown selections", func(t *testing.T) {
		sess, host := newHost(t)
		cases := []struct {
			name  string
			id    sdk.SessionConfigId
			value sdk.SessionConfigValueId
		}{
			{name: "unknown id", id: sdk.SessionConfigId("bogus"), value: "plan"},
			{name: "unknown mode", id: configOptionMode, value: "yolo"},
			{name: "unknown model", id: configOptionModel, value: "ghost"},
		}
		for _, tc := range cases {
			options, err := applyOption(ctx, host, tc.id, tc.value)
			if !errors.Is(err, errInvalidConfigOption) {
				t.Errorf("applyOption(%q, %q) error = %v, want errInvalidConfigOption", tc.id, tc.value, err)
			}
			if options != nil {
				t.Errorf("applyOption(%q, %q) options = %v, want nil on error", tc.id, tc.value, options)
			}
		}
		if got := sess.Mode(); got != config.ExecutionModeBuild {
			t.Errorf("session mode = %q, want build", got)
		}
	})
	t.Run("thought_level without an active model", func(t *testing.T) {
		cfg := config.Config{Modes: config.ModesConfig{Default: config.ExecutionModeBuild}}
		sess := newConfigOptionTestSession(t, cfg, nil)
		host := &configOptionTestHost{
			session: sess,
			resolved: map[string]provider.ResolvedModel{
				"": {Reasoning: provider.ReasoningCapabilities{SupportedEfforts: []string{"low"}}},
			},
		}
		if _, err := applyOption(ctx, host, configOptionThoughtLevel, "low"); !errors.Is(err, errNoActiveModel) {
			t.Fatalf("apply thought level error = %v, want errNoActiveModel", err)
		}
	})
	t.Run("reports an unavailable session", func(t *testing.T) {
		if _, err := applyOption(ctx, &configOptionTestHost{}, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan)); !errors.Is(err, errSessionRuntimeUnavailable) {
			t.Fatalf("apply option error = %v, want errSessionRuntimeUnavailable", err)
		}
	})
}

func TestCurrentModeValueAndModesState(t *testing.T) {
	options := buildPreHostConfigOptions(configOptionTestConfig(nil), map[sdk.SessionConfigId]sdk.SessionConfigValueId{
		configOptionMode: sdk.SessionConfigValueId(config.ExecutionModePlan),
	})
	mode, ok := currentModeValue(options)
	if !ok || mode != sdk.SessionModeId(config.ExecutionModePlan) {
		t.Fatalf("currentModeValue = %q, %t, want plan, true", mode, ok)
	}
	if _, ok := currentModeValue(nil); ok {
		t.Error("currentModeValue(nil) reported a mode")
	}

	cases := []struct {
		name    string
		current sdk.SessionModeId
		want    sdk.SessionModeId
	}{
		{name: "plan", current: sdk.SessionModeId(config.ExecutionModePlan), want: sdk.SessionModeId(config.ExecutionModePlan)},
		{name: "build", current: sdk.SessionModeId(config.ExecutionModeBuild), want: sdk.SessionModeId(config.ExecutionModeBuild)},
		{name: "empty defaults to build", current: "", want: sdk.SessionModeId(config.ExecutionModeBuild)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state := sessionModesState(tc.current)
			if state.CurrentModeId != tc.want {
				t.Errorf("CurrentModeId = %q, want %q", state.CurrentModeId, tc.want)
			}
			wantModes := []sdk.SessionMode{
				{Id: sdk.SessionModeId(config.ExecutionModePlan), Name: "Plan"},
				{Id: sdk.SessionModeId(config.ExecutionModeBuild), Name: "Build"},
			}
			if len(state.AvailableModes) != len(wantModes) {
				t.Fatalf("AvailableModes = %v, want %v", state.AvailableModes, wantModes)
			}
			for i, wantMode := range wantModes {
				if state.AvailableModes[i].Id != wantMode.Id || state.AvailableModes[i].Name != wantMode.Name {
					t.Errorf("AvailableModes[%d] = %+v, want %+v", i, state.AvailableModes[i], wantMode)
				}
			}
		})
	}
}

func TestConfigOptionStoreSeedLoaded(t *testing.T) {
	store := newConfigOptionStore(configOptionTestConfig(nil))
	store.seedLoaded(map[sdk.SessionConfigId]sdk.SessionConfigValueId{
		configOptionMode:               sdk.SessionConfigValueId(config.ExecutionModePlan),
		configOptionModel:              "slow",
		configOptionOrchestration:      "bogus",
		sdk.SessionConfigId("unknown"): "value",
	})
	options := store.options()
	assertConfigOptionCurrent(t, options, configOptionMode, sdk.SessionConfigValueId(config.ExecutionModePlan))
	assertConfigOptionCurrent(t, options, configOptionModel, "slow")
	assertConfigOptionCurrent(t, options, configOptionOrchestration, sdk.SessionConfigValueId(config.OrchestrationLevelStandard))
	if got := store.pendingCount(); got != 0 {
		t.Errorf("pending selections after seedLoaded = %d, want 0", got)
	}

	options, err := store.set(configOptionModel, "fast")
	if err != nil {
		t.Fatalf("set model: %v", err)
	}
	assertConfigOptionCurrent(t, options, configOptionModel, "fast")
	if got := store.pendingCount(); got != 1 {
		t.Errorf("pending selections after set = %d, want 1", got)
	}
}

// configOptionEventRecorder records session events and callbacks in the order
// they fire so pending apply order can be asserted.
type configOptionEventRecorder struct {
	mu     sync.Mutex
	events []string
}

func (r *configOptionEventRecorder) record(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, event)
}

func (r *configOptionEventRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}
