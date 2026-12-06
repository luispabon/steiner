package interactive

import (
	"reflect"
	"testing"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/oneshot"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

var (
	wantSubAgentRoleKeys = []string{"code", "documentor", "evaluate", "explore", "research", "review", "sanity_check", "vision"}
	wantOneShotRoleKeys  = []string{"plan", "implement", "review"}
	wantHandoffRoleKeys  = []string{"implement", "review", "build"}
)

func TestBuildProfilePreviews(t *testing.T) {
	tests := []struct {
		name     string
		profiles map[string]config.ModelProfile
		want     map[string]ProfilePreview
	}{
		{
			name:     "nil input returns an empty non-nil map",
			profiles: nil,
			want:     map[string]ProfilePreview{},
		},
		{
			name:     "empty input returns an empty non-nil map",
			profiles: map[string]config.ModelProfile{},
			want:     map[string]ProfilePreview{},
		},
		{
			name: "blank roles inherit the trimmed profile default",
			profiles: map[string]config.ModelProfile{
				"default": {DefaultModel: " openai/gpt-5 "},
			},
			want: map[string]ProfilePreview{
				"default": func() ProfilePreview {
					preview := inheritedPreview("openai/gpt-5")
					preview.CompactionFallback = ProfileAssignment{}
					return preview
				}(),
			},
		},
		{
			name: "explicit roles stay explicit when equal to the default",
			profiles: map[string]config.ModelProfile{
				"default": {
					DefaultModel:       " openai/gpt-5 ",
					Advisor:            "openai/gpt-5",
					CompactionFallback: " anthropic/claude-fallback ",
					SubAgents: map[string]string{
						"code":       "openai/gpt-5",
						"documentor": " anthropic/claude-doc ",
						"vision":     "openai/gpt-5",
					},
					OneShot: map[string]string{
						"plan":      "openai/gpt-5",
						"implement": " provider/raw-model ",
					},
					WorkflowHandoff: map[string]string{
						"implement": "openai/gpt-5",
						"build":     " provider/build-model ",
					},
				},
			},
			want: map[string]ProfilePreview{
				"default": {
					DefaultModel:       assignedPreview("openai/gpt-5"),
					Advisor:            assignedPreview("openai/gpt-5"),
					CompactionFallback: assignedPreview("anthropic/claude-fallback"),
					SubAgents: buildExpectedRoles(wantSubAgentRoleKeys, func(key string) ProfileAssignment {
						switch key {
						case "code", "vision":
							return assignedPreview("openai/gpt-5")
						case "documentor":
							return assignedPreview("anthropic/claude-doc")
						default:
							return inheritedAssignment("openai/gpt-5")
						}
					}),
					OneShot: buildExpectedRoles(wantOneShotRoleKeys, func(key string) ProfileAssignment {
						switch key {
						case "plan":
							return assignedPreview("openai/gpt-5")
						case "implement":
							return assignedPreview("provider/raw-model")
						default:
							return inheritedAssignment("openai/gpt-5")
						}
					}),
					WorkflowHandoff: buildExpectedRoles(wantHandoffRoleKeys, func(key string) ProfileAssignment {
						switch key {
						case "implement":
							return assignedPreview("openai/gpt-5")
						case "build":
							return assignedPreview("provider/build-model")
						default:
							return inheritedAssignment("openai/gpt-5")
						}
					}),
				},
			},
		},
		{
			name: "missing or whitespace default leaves inheriting roles unassigned",
			profiles: map[string]config.ModelProfile{
				"default": {
					DefaultModel:       "   ",
					Advisor:            "  ",
					CompactionFallback: " \t ",
					SubAgents:          map[string]string{"code": "  "},
					OneShot:            map[string]string{"plan": "\t"},
					WorkflowHandoff:    map[string]string{"build": " "},
				},
			},
			want: map[string]ProfilePreview{
				"default": unassignedPreview(),
			},
		},
		{
			name:     "zero-value profile emits canonical roles with no assignments",
			profiles: map[string]config.ModelProfile{"default": {}},
			want:     map[string]ProfilePreview{"default": unassignedPreview()},
		},
		{
			name: "explicit roles remain assigned without a default",
			profiles: map[string]config.ModelProfile{
				"custom": {
					Advisor:            "provider/advisor",
					CompactionFallback: "provider/fallback",
					SubAgents:          map[string]string{"code": "provider/code", "vision": "provider/vision"},
					OneShot:            map[string]string{"review": "provider/review"},
					WorkflowHandoff:    map[string]string{"build": "provider/build"},
				},
			},
			want: map[string]ProfilePreview{
				"custom": {
					Advisor:            assignedPreview("provider/advisor"),
					CompactionFallback: assignedPreview("provider/fallback"),
					SubAgents: buildExpectedRoles(wantSubAgentRoleKeys, func(key string) ProfileAssignment {
						switch key {
						case "code":
							return assignedPreview("provider/code")
						case "vision":
							return assignedPreview("provider/vision")
						default:
							return ProfileAssignment{}
						}
					}),
					OneShot: buildExpectedRoles(wantOneShotRoleKeys, func(key string) ProfileAssignment {
						if key == "review" {
							return assignedPreview("provider/review")
						}
						return ProfileAssignment{}
					}),
					WorkflowHandoff: buildExpectedRoles(wantHandoffRoleKeys, func(key string) ProfileAssignment {
						if key == "build" {
							return assignedPreview("provider/build")
						}
						return ProfileAssignment{}
					}),
				},
			},
		},
		{
			name: "unknown role keys are ignored",
			profiles: map[string]config.ModelProfile{
				"default": {
					DefaultModel:    "openai/gpt-5",
					SubAgents:       map[string]string{"bogus": "provider/bogus", "code": "provider/code"},
					OneShot:         map[string]string{"bogus": "provider/bogus"},
					WorkflowHandoff: map[string]string{"bogus": "provider/bogus"},
				},
			},
			want: map[string]ProfilePreview{
				"default": func() ProfilePreview {
					preview := inheritedPreview("openai/gpt-5")
					preview.CompactionFallback = ProfileAssignment{}
					preview.SubAgents[0].Assignment = assignedPreview("provider/code")
					return preview
				}(),
			},
		},
		{
			name: "profiles inherit only their own default",
			profiles: map[string]config.ModelProfile{
				"one": {DefaultModel: "provider/one"},
				"two": {DefaultModel: "provider/two"},
			},
			want: map[string]ProfilePreview{
				"one": inheritedPreview("provider/one"),
				"two": inheritedPreview("provider/two"),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := BuildProfilePreviews(tt.profiles)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("BuildProfilePreviews() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestBuildProfilePreviewsRoleOrder(t *testing.T) {
	preview := BuildProfilePreviews(map[string]config.ModelProfile{
		"default": {DefaultModel: "provider/default"},
	})["default"]

	tests := []struct {
		name string
		got  []ProfileRoleAssignment
		want []string
	}{
		{name: "sub agents", got: preview.SubAgents, want: wantSubAgentRoleKeys},
		{name: "oneshot", got: preview.OneShot, want: wantOneShotRoleKeys},
		{name: "workflow handoff", got: preview.WorkflowHandoff, want: wantHandoffRoleKeys},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := roleKeys(tt.got); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("role order = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBuildProfilePreviewsSubAgentInventoryMatchesDelegation(t *testing.T) {
	preview := BuildProfilePreviews(map[string]config.ModelProfile{
		"default": {DefaultModel: "provider/default"},
	})["default"]

	agentTypes := delegation.AllAgentTypes()
	want := make([]string, 0, len(agentTypes))
	for _, agentType := range agentTypes {
		want = append(want, string(agentType))
	}

	assertSameRoleSet(t, "sub agent", roleKeys(preview.SubAgents), want)
}

func TestBuildProfilePreviewsOneShotInventoryMatchesOneShotPhases(t *testing.T) {
	preview := BuildProfilePreviews(map[string]config.ModelProfile{
		"default": {DefaultModel: "provider/default"},
	})["default"]

	want := []string{
		string(oneshot.PhasePlan),
		string(oneshot.PhaseImplement),
		string(oneshot.PhaseReview),
	}
	assertSameRoleSet(t, "oneshot", roleKeys(preview.OneShot), want)
}

func TestBuildProfilePreviewsHandoffInventoryMatchesWorkflowTargets(t *testing.T) {
	properties, ok := builtin.WorkflowHandoffSchema()["properties"].(map[string]any)
	if !ok {
		t.Fatal("workflow_handoff schema properties are not an object")
	}
	next, ok := properties["next"].(map[string]any)
	if !ok {
		t.Fatal("workflow_handoff next schema is not an object")
	}
	want, ok := next["enum"].([]string)
	if !ok {
		t.Fatal("workflow_handoff next enum is not a string slice")
	}

	preview := BuildProfilePreviews(map[string]config.ModelProfile{
		"default": {DefaultModel: "provider/default"},
	})["default"]
	assertSameRoleSet(t, "workflow handoff", roleKeys(preview.WorkflowHandoff), want)
}

func TestBuildProfilePreviewsDoesNotRetainOrMutateInput(t *testing.T) {
	subAgents := map[string]string{"code": "provider/code"}
	oneShot := map[string]string{"plan": "provider/plan"}
	handoff := map[string]string{"build": "provider/build"}
	profiles := map[string]config.ModelProfile{
		"default": {
			DefaultModel:    "provider/default",
			SubAgents:       subAgents,
			OneShot:         oneShot,
			WorkflowHandoff: handoff,
		},
	}

	previews := BuildProfilePreviews(profiles)

	subAgents["code"] = "provider/changed"
	oneShot["plan"] = "provider/changed"
	handoff["build"] = "provider/changed"
	profiles["default"] = config.ModelProfile{DefaultModel: "provider/changed"}

	preview := previews["default"]
	if preview.DefaultModel != assignedPreview("provider/default") {
		t.Fatalf("DefaultModel = %#v, want %#v", preview.DefaultModel, assignedPreview("provider/default"))
	}
	if got := preview.SubAgents[0].Assignment.Reference; got != "provider/code" {
		t.Fatalf("sub agent code = %q, want %q", got, "provider/code")
	}
	if got := preview.OneShot[0].Assignment.Reference; got != "provider/plan" {
		t.Fatalf("oneshot plan = %q, want %q", got, "provider/plan")
	}
	if got := preview.WorkflowHandoff[2].Assignment.Reference; got != "provider/build" {
		t.Fatalf("handoff build = %q, want %q", got, "provider/build")
	}
}

func inheritedPreview(defaultModel string) ProfilePreview {
	return ProfilePreview{
		DefaultModel:       assignedPreview(defaultModel),
		Advisor:            inheritedAssignment(defaultModel),
		CompactionFallback: ProfileAssignment{},
		SubAgents: buildExpectedRoles(wantSubAgentRoleKeys, func(string) ProfileAssignment {
			return inheritedAssignment(defaultModel)
		}),
		OneShot: buildExpectedRoles(wantOneShotRoleKeys, func(string) ProfileAssignment {
			return inheritedAssignment(defaultModel)
		}),
		WorkflowHandoff: buildExpectedRoles(wantHandoffRoleKeys, func(string) ProfileAssignment {
			return inheritedAssignment(defaultModel)
		}),
	}
}

func unassignedPreview() ProfilePreview {
	return ProfilePreview{
		SubAgents:       buildExpectedRoles(wantSubAgentRoleKeys, func(string) ProfileAssignment { return ProfileAssignment{} }),
		OneShot:         buildExpectedRoles(wantOneShotRoleKeys, func(string) ProfileAssignment { return ProfileAssignment{} }),
		WorkflowHandoff: buildExpectedRoles(wantHandoffRoleKeys, func(string) ProfileAssignment { return ProfileAssignment{} }),
	}
}

func buildExpectedRoles(keys []string, assignmentFor func(string) ProfileAssignment) []ProfileRoleAssignment {
	assignments := make([]ProfileRoleAssignment, 0, len(keys))
	for _, key := range keys {
		assignments = append(assignments, ProfileRoleAssignment{Key: key, Assignment: assignmentFor(key)})
	}
	return assignments
}

func roleKeys(assignments []ProfileRoleAssignment) []string {
	keys := make([]string, 0, len(assignments))
	for _, assignment := range assignments {
		keys = append(keys, assignment.Key)
	}
	return keys
}

func keySet(keys []string) map[string]bool {
	set := make(map[string]bool, len(keys))
	for _, key := range keys {
		set[key] = true
	}
	return set
}

func assertSameRoleSet(t *testing.T, label string, got, want []string) {
	t.Helper()
	if len(got) != len(want) || !reflect.DeepEqual(keySet(got), keySet(want)) {
		t.Fatalf("%s keys = %v, want canonical keys %v", label, got, want)
	}
}

func assignedPreview(reference string) ProfileAssignment {
	return ProfileAssignment{Reference: reference}
}

func inheritedAssignment(reference string) ProfileAssignment {
	return ProfileAssignment{Reference: reference, Inherited: true}
}
