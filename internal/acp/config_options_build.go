package acp

import (
	"strings"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/provider"
)

// buildPreHostConfigOptions renders the option list offered before the session
// host exists. pending selects override the configured current values.
func buildPreHostConfigOptions(cfg config.Config, pending map[sdk.SessionConfigId]sdk.SessionConfigValueId) []sdk.SessionConfigOption {
	current := func(id sdk.SessionConfigId, fallback sdk.SessionConfigValueId) sdk.SessionConfigValueId {
		if value, ok := pending[id]; ok {
			return value
		}
		return fallback
	}
	aliases := interactive.BuildModelProjection(cfg).AliasNames
	options := []sdk.SessionConfigOption{
		modeConfigOption(current(configOptionMode, modeOptionValue(cfg.Modes.Default))),
		modelConfigOption(current(configOptionModel, preHostModelValue(cfg)), aliasSelectOptions(aliases)),
	}
	if names := interactive.SortedProfileNames(cfg.Models.Profiles); len(names) > 0 {
		options = append(options, profileConfigOption(current(configOptionProfile, sdk.SessionConfigValueId(cfg.Models.Effective.ProfileName)), names))
	}
	return append(options, orchestrationConfigOption(current(configOptionOrchestration, orchestrationOptionValue(cfg.SubAgent.OrchestrationLevel))))
}

// buildHostConfigOptions renders the option list from the live host: the
// session supplies current values and the host supplies model choices and
// reasoning efforts.
func buildHostConfigOptions(host configOptionHost) []sdk.SessionConfigOption {
	sess := host.Session()
	if sess == nil {
		return nil
	}
	options := []sdk.SessionConfigOption{
		modeConfigOption(modeOptionValue(sess.Mode())),
		modelConfigOption(sdk.SessionConfigValueId(currentModelRef(sess)), choiceSelectOptions(host.ModelChoices())),
	}
	if thought, ok := thoughtLevelConfigOption(host, sess); ok {
		options = append(options, thought)
	}
	if profiles := sess.Config().Models.Profiles; len(profiles) > 0 {
		names := interactive.SortedProfileNames(profiles)
		options = append(options, profileConfigOption(sdk.SessionConfigValueId(sess.CurrentEffective().ProfileName), names))
	}
	return append(options, orchestrationConfigOption(orchestrationOptionValue(sess.OrchestrationLevel())))
}

// thoughtLevelConfigOption renders the thought_level option for the active
// model, or ok=false when that model exposes no reasoning efforts.
func thoughtLevelConfigOption(host configOptionHost, sess *interactive.Session) (sdk.SessionConfigOption, bool) {
	resolved, err := host.ResolveModel(currentModelRef(sess))
	if err != nil || len(resolved.Reasoning.SupportedEfforts) == 0 {
		return sdk.SessionConfigOption{}, false
	}
	options := make([]sdk.SessionConfigSelectOption, 0, len(resolved.Reasoning.SupportedEfforts)+1)
	options = append(options, sdk.SessionConfigSelectOption{Value: configOptionDefaultValue, Name: "Default"})
	for _, effort := range resolved.Reasoning.SupportedEfforts {
		options = append(options, sdk.SessionConfigSelectOption{Value: sdk.SessionConfigValueId(effort), Name: effort})
	}
	current := configOptionDefaultValue
	if override := sess.CurrentReasoningOverride(); override.Kind == provider.ReasoningOverrideEffort && strings.TrimSpace(override.Effort) != "" {
		current = sdk.SessionConfigValueId(override.Effort)
	}
	return selectConfigOption(configOptionThoughtLevel, sdk.SessionConfigOptionCategoryThoughtLevel, "Thought level", current, options), true
}

// preHostModelValue selects the configured active orchestrator model, falling
// back to the profile default.
func preHostModelValue(cfg config.Config) sdk.SessionConfigValueId {
	if alias := strings.TrimSpace(cfg.Models.Effective.ActiveOrchestratorModel); alias != "" {
		return sdk.SessionConfigValueId(alias)
	}
	return sdk.SessionConfigValueId(strings.TrimSpace(cfg.Models.Effective.DefaultModel))
}

// currentModelRef selects the live session's active model, falling back to the
// effective profile default.
func currentModelRef(sess *interactive.Session) string {
	if alias := strings.TrimSpace(sess.CurrentModelAlias()); alias != "" {
		return alias
	}
	return strings.TrimSpace(sess.CurrentEffective().DefaultModel)
}

func modeOptionValue(mode config.ExecutionMode) sdk.SessionConfigValueId {
	if mode == config.ExecutionModePlan {
		return sdk.SessionConfigValueId(config.ExecutionModePlan)
	}
	return sdk.SessionConfigValueId(config.ExecutionModeBuild)
}

func orchestrationOptionValue(level config.OrchestrationLevel) sdk.SessionConfigValueId {
	if level == config.OrchestrationLevelLow {
		return sdk.SessionConfigValueId(config.OrchestrationLevelLow)
	}
	return sdk.SessionConfigValueId(config.OrchestrationLevelStandard)
}

func modeConfigOption(current sdk.SessionConfigValueId) sdk.SessionConfigOption {
	return selectConfigOption(configOptionMode, sdk.SessionConfigOptionCategoryMode, "Mode", current, []sdk.SessionConfigSelectOption{
		{Value: sdk.SessionConfigValueId(config.ExecutionModePlan), Name: "Plan"},
		{Value: sdk.SessionConfigValueId(config.ExecutionModeBuild), Name: "Build"},
	})
}

func modelConfigOption(current sdk.SessionConfigValueId, options []sdk.SessionConfigSelectOption) sdk.SessionConfigOption {
	return selectConfigOption(configOptionModel, sdk.SessionConfigOptionCategoryModel, "Model", current, options)
}

func profileConfigOption(current sdk.SessionConfigValueId, names []string) sdk.SessionConfigOption {
	options := make([]sdk.SessionConfigSelectOption, 0, len(names))
	for _, name := range names {
		options = append(options, sdk.SessionConfigSelectOption{Value: sdk.SessionConfigValueId(name), Name: name})
	}
	return selectConfigOption(configOptionProfile, configOptionCategoryProfile, "Profile", current, options)
}

func orchestrationConfigOption(current sdk.SessionConfigValueId) sdk.SessionConfigOption {
	return selectConfigOption(configOptionOrchestration, configOptionCategoryOrchestration, "Orchestration", current, []sdk.SessionConfigSelectOption{
		{Value: sdk.SessionConfigValueId(config.OrchestrationLevelStandard), Name: "Standard"},
		{Value: sdk.SessionConfigValueId(config.OrchestrationLevelLow), Name: "Low"},
	})
}

func aliasSelectOptions(names []string) []sdk.SessionConfigSelectOption {
	options := make([]sdk.SessionConfigSelectOption, 0, len(names))
	for _, name := range names {
		options = append(options, sdk.SessionConfigSelectOption{Value: sdk.SessionConfigValueId(name), Name: name})
	}
	return options
}

func choiceSelectOptions(choices []modelcatalog.ModelChoice) []sdk.SessionConfigSelectOption {
	options := make([]sdk.SessionConfigSelectOption, 0, len(choices))
	for _, choice := range choices {
		name := strings.TrimSpace(choice.Display)
		if name == "" {
			name = choice.Ref
		}
		options = append(options, sdk.SessionConfigSelectOption{Value: sdk.SessionConfigValueId(choice.Ref), Name: name})
	}
	return options
}

func selectConfigOption(id sdk.SessionConfigId, category sdk.SessionConfigOptionCategory, name string, current sdk.SessionConfigValueId, options []sdk.SessionConfigSelectOption) sdk.SessionConfigOption {
	if options == nil {
		options = []sdk.SessionConfigSelectOption{}
	}
	ungrouped := sdk.SessionConfigSelectOptionsUngrouped(options)
	option := sdk.NewSessionConfigOptionSelect(current, sdk.SessionConfigSelectOptions{Ungrouped: &ungrouped})
	option.Select.Id = id
	option.Select.Name = name
	option.Select.Category = &category
	return option
}
