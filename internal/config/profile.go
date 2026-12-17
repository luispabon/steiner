package config

import (
	"errors"
	"fmt"
	"strings"
)

// SelectionConfig holds runtime model selections that do not come from config files.
type SelectionConfig struct {
	Profile       string `yaml:"-"`
	ModelOverride string `yaml:"-"`
}

func copyStringMap(src map[string]string) map[string]string {
	if src == nil {
		return nil
	}
	dst := make(map[string]string, len(src))
	for key, value := range src {
		dst[key] = value
	}
	return dst
}

// ResolveProfile returns a copy of the selected profile. Profiles are
// independent: a named profile never inherits assignments from default, so
// omitted roles fall back to that profile's own default_model when used. An
// empty name selects default.
func ResolveProfile(cfg *Config, name string) (ModelProfile, error) {
	if cfg == nil {
		return ModelProfile{}, errors.New("resolve profile: config is nil")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "default"
	}
	selected, ok := cfg.Models.Profiles[name]
	if !ok {
		return ModelProfile{}, fmt.Errorf("resolve profile %q: profile is not defined", name)
	}
	if strings.TrimSpace(selected.DefaultModel) == "" {
		return ModelProfile{}, fmt.Errorf("resolve profile %q: models.profiles.%s.default_model is required", name, name)
	}
	effective := cloneProfile(selected)
	if err := validateResolvedProfile(cfg, name, effective); err != nil {
		return ModelProfile{}, err
	}
	return effective, nil
}

func validateResolvedProfile(cfg *Config, name string, profile ModelProfile) error {
	prefix := fmt.Sprintf("models.profiles[%q]", name)
	var problems validationProblems
	if !IsValidModelReference(cfg, profile.DefaultModel) {
		problems.addUnsafe(fmt.Sprintf("%s.default_model %q is not defined in models.definitions or providers", prefix, profile.DefaultModel))
	}
	validateOptionalModelReference(&problems, prefix, "advisor", profile.Advisor, cfg)
	validateOptionalModelReference(&problems, prefix, "compaction_fallback", profile.CompactionFallback, cfg)
	validateModelReferenceMap(&problems, prefix+".sub_agents", "agent type", profile.SubAgents, validAgentTypes, *cfg)
	validateModelReferenceMap(&problems, prefix+".oneshot", "phase", profile.OneShot, validOneShotPhases, *cfg)
	validateModelReferenceMap(&problems, prefix+".workflow_handoff", "destination", profile.WorkflowHandoff, validWorkflowHandoffDestinations, *cfg)
	if len(problems.messages) > 0 {
		return fmt.Errorf("resolve profile %q: %s", name, strings.Join(problems.messages, "; "))
	}
	return nil
}

// ResolveEffectiveAssignments resolves all assignments for one selected profile.
// A blank name selects default. When no name is given and no default profile
// is declared, the result is unselected (zero assignments, empty ProfileName)
// instead of an arbitrary named profile.
func ResolveEffectiveAssignments(cfg *Config, name string) (EffectiveModelAssignments, error) {
	selected := strings.TrimSpace(name)
	if selected == "" {
		if cfg != nil {
			if _, ok := cfg.Models.Profiles["default"]; !ok {
				return EffectiveModelAssignments{}, nil
			}
		}
		selected = "default"
	}
	profile, err := ResolveProfile(cfg, selected)
	if err != nil {
		return EffectiveModelAssignments{}, err
	}
	return EffectiveModelAssignments{
		ProfileName:             selected,
		DefaultModel:            profile.DefaultModel,
		Advisor:                 profile.Advisor,
		CompactionFallback:      profile.CompactionFallback,
		SubAgents:               copyStringMap(profile.SubAgents),
		OneShot:                 copyStringMap(profile.OneShot),
		WorkflowHandoff:         copyStringMap(profile.WorkflowHandoff),
		ActiveOrchestratorModel: profile.DefaultModel,
	}, nil
}

// validateOptionalModelReference appends a problem when value is set but does
// not name a defined model. An empty value means the role is unassigned.
func validateOptionalModelReference(problems *validationProblems, prefix, field, value string, cfg *Config) {
	if value == "" || IsValidModelReference(cfg, value) {
		return
	}
	problems.addUnsafe(fmt.Sprintf("%s.%s %q is not defined in models.definitions or providers", prefix, field, value))
}

func cloneProfile(src ModelProfile) ModelProfile {
	src.SubAgents = copyStringMap(src.SubAgents)
	src.OneShot = copyStringMap(src.OneShot)
	src.WorkflowHandoff = copyStringMap(src.WorkflowHandoff)
	return src
}
