package interactive

import (
	"strings"

	"github.com/luispabon/steiner/internal/config"
)

// ProfileAssignment is one resolved model reference in a profile preview.
// Inherited reports that the role had no explicit assignment and took the
// profile's own default model.
type ProfileAssignment struct {
	Reference string
	Inherited bool
}

// ProfileRoleAssignment pairs a canonical role key with its assignment.
type ProfileRoleAssignment struct {
	Key        string
	Assignment ProfileAssignment
}

// ProfilePreview is the deterministic projection of one configured profile.
// Role slices always list every canonical key in preview order; assignments
// that inherit are resolved against the profile's own default model.
// DefaultModel is never inherited: it reports the profile's own reference,
// which may be empty.
type ProfilePreview struct {
	DefaultModel       ProfileAssignment
	Advisor            ProfileAssignment
	CompactionFallback ProfileAssignment
	SubAgents          []ProfileRoleAssignment
	OneShot            []ProfileRoleAssignment
	WorkflowHandoff    []ProfileRoleAssignment
}

type previewRoleSpec struct {
	key            string
	inheritDefault bool
}

var (
	previewSubAgentRoles = []previewRoleSpec{
		{key: "code", inheritDefault: true},
		{key: "documentor", inheritDefault: true},
		{key: "evaluate", inheritDefault: true},
		{key: "explore", inheritDefault: true},
		{key: "research", inheritDefault: true},
		{key: "review", inheritDefault: true},
		{key: "sanity_check", inheritDefault: true},
		// A blank vision alias disables the vision tool instead of inheriting.
		{key: "vision"},
	}
	previewOneShotRoles = []previewRoleSpec{
		{key: "plan", inheritDefault: true},
		{key: "implement", inheritDefault: true},
		{key: "review", inheritDefault: true},
	}
	previewHandoffRoles = []previewRoleSpec{
		{key: "implement", inheritDefault: true},
		{key: "review", inheritDefault: true},
		{key: "build", inheritDefault: true},
	}
)

// BuildProfilePreviews projects every configured profile into a preview keyed
// by profile name. It reads only the profiles map, preserves references
// verbatim apart from trimming outer whitespace, and returns an empty non-nil
// map for empty input.
func BuildProfilePreviews(profiles map[string]config.ModelProfile) map[string]ProfilePreview {
	previews := make(map[string]ProfilePreview, len(profiles))
	for name, profile := range profiles {
		defaultModel := ProfileAssignment{Reference: strings.TrimSpace(profile.DefaultModel)}
		previews[name] = ProfilePreview{
			DefaultModel: defaultModel,
			Advisor: resolvePreviewAssignment(
				profile.Advisor, defaultModel.Reference, true,
			),
			CompactionFallback: resolvePreviewAssignment(
				profile.CompactionFallback, defaultModel.Reference, false,
			),
			SubAgents:       buildPreviewRoleAssignments(previewSubAgentRoles, profile.SubAgents, defaultModel.Reference),
			OneShot:         buildPreviewRoleAssignments(previewOneShotRoles, profile.OneShot, defaultModel.Reference),
			WorkflowHandoff: buildPreviewRoleAssignments(previewHandoffRoles, profile.WorkflowHandoff, defaultModel.Reference),
		}
	}
	return previews
}

func resolvePreviewAssignment(value, defaultModel string, inheritDefault bool) ProfileAssignment {
	reference := strings.TrimSpace(value)
	if reference != "" {
		return ProfileAssignment{Reference: reference}
	}
	if inheritDefault && defaultModel != "" {
		return ProfileAssignment{Reference: defaultModel, Inherited: true}
	}
	return ProfileAssignment{}
}

func buildPreviewRoleAssignments(specs []previewRoleSpec, values map[string]string, defaultModel string) []ProfileRoleAssignment {
	assignments := make([]ProfileRoleAssignment, 0, len(specs))
	for _, spec := range specs {
		assignments = append(assignments, ProfileRoleAssignment{
			Key:        spec.key,
			Assignment: resolvePreviewAssignment(values[spec.key], defaultModel, spec.inheritDefault),
		})
	}
	return assignments
}
