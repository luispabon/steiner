package tui

import (
	"strings"
	"testing"
)

func TestParseInputHandlesConfigCommand(t *testing.T) {
	t.Parallel()
	action := parseInputWithSkills("/config", nil, nil)
	if !action.inspectConfig {
		t.Fatal("inspectConfig = false, want true")
	}
	if action.submit != "" {
		t.Fatalf("submit = %q, want empty", action.submit)
	}
}

// The dispatch table submits action.submit as both the submitted prompt and
// the display text, which matches handleEnter's trimmed composer value. Pin
// the parser side of that invariant so a parser change that rewrites submit
// text fails here instead of silently diverging from the display.
func TestParseInputSubmitMatchesTrimmedComposerValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		composer string
	}{
		{name: "plain text", composer: "hello world"},
		{name: "surrounding whitespace", composer: "  hello world \t"},
		{name: "unknown slash command", composer: "  /unknown arg  "},
		{name: "slash command prefix is text", composer: "/compactX"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			trimmed := strings.TrimSpace(tc.composer)
			action := parseInputWithSkills(trimmed, nil, nil)
			if action.submit != trimmed {
				t.Fatalf("submit = %q, want trimmed composer value %q", action.submit, trimmed)
			}
		})
	}
}

func TestParseInputHandlesCompactionSteering(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    string
		steering string
		submit   string
	}{
		{name: "bare", input: "/compact"},
		{name: "steered", input: "/compact some steering", steering: "some steering"},
		{name: "whitespace only", input: "/compact   "},
		{name: "prefix is text", input: "/compactX", submit: "/compactX"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			action := parseInputWithSkills(tt.input, nil, nil)
			if action.compaction != (tt.submit == "") {
				t.Fatalf("compaction = %v, want %v", action.compaction, tt.submit == "")
			}
			if action.compactionSteering != tt.steering {
				t.Fatalf("compactionSteering = %q, want %q", action.compactionSteering, tt.steering)
			}
			if action.submit != tt.submit {
				t.Fatalf("submit = %q, want %q", action.submit, tt.submit)
			}
		})
	}
}

func TestBuildCompletionCandidatesIncludesConfig(t *testing.T) {
	t.Parallel()
	got := buildCompletionCandidates("/co", nil, false)
	if len(got) != 2 {
		t.Fatalf("candidates = %#v, want 2 candidates", got)
	}
	if got[0] != "/compact" || got[1] != "/config" {
		t.Fatalf("candidates = %#v, want [/compact, /config]", got)
	}
}

func TestParseInputHandlesResumeCommand(t *testing.T) {
	t.Parallel()
	action := parseInputWithSkills("/resume", nil, nil)
	if !action.requestSessionPicker {
		t.Fatal("requestSessionPicker = false, want true")
	}
	if action.submit != "" {
		t.Fatalf("submit = %q, want empty", action.submit)
	}
}

func TestParseInputHandlesListFiles(t *testing.T) {
	t.Parallel()
	t.Run("no path defaults to working directory", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/ls", nil, nil)
		if !action.listFiles {
			t.Fatal("listFiles = false, want true")
		}
		if action.listFilesPath != "" {
			t.Fatalf("listFilesPath = %q, want empty", action.listFilesPath)
		}
	})

	t.Run("with path argument", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/ls internal/", nil, nil)
		if !action.listFiles {
			t.Fatal("listFiles = false, want true")
		}
		if action.listFilesPath != "internal/" {
			t.Fatalf("listFilesPath = %q, want internal/", action.listFilesPath)
		}
	})

	t.Run("submits as text without slash", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("ls", nil, nil)
		if action.listFiles {
			t.Fatal("listFiles = true, want false for text without slash")
		}
		if action.submit != "ls" {
			t.Fatalf("submit = %q, want ls", action.submit)
		}
	})

	t.Run("buildCompletionCandidates includes ls", func(t *testing.T) {
		t.Parallel()
		got := buildCompletionCandidates("/l", nil, false)
		found := false
		for _, c := range got {
			if c == "/ls" {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("candidates = %#v, want /ls included", got)
		}
	})
}

func TestParseInputHandlesSkillInvocation(t *testing.T) {
	t.Parallel()
	t.Run("direct invocation", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/mykill", nil, []string{"mykill"})
		if action.invokeSkill != "mykill" {
			t.Fatalf("invokeSkill = %q, want mykill", action.invokeSkill)
		}
		if action.invokeSkillArgs != "" {
			t.Fatalf("invokeSkillArgs = %q, want empty", action.invokeSkillArgs)
		}
	})

	t.Run("invocation with args", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/mykill some args here", nil, []string{"mykill"})
		if action.invokeSkill != "mykill" {
			t.Fatalf("invokeSkill = %q, want mykill", action.invokeSkill)
		}
		if action.invokeSkillArgs != "some args here" {
			t.Fatalf("invokeSkillArgs = %q, want 'some args here'", action.invokeSkillArgs)
		}
	})

	t.Run("unknown skill is submitted as text", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/unknownSkill", nil, []string{"mykill"})
		if action.submit != "/unknownSkill" {
			t.Fatalf("submit = %q, want /unknownSkill", action.submit)
		}
		if action.invokeSkill != "" {
			t.Fatalf("invokeSkill = %q, want empty", action.invokeSkill)
		}
	})

	t.Run("prefix match does not invoke different skill", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/mykill-extra", nil, []string{"mykill"})
		if action.invokeSkill != "" {
			t.Fatalf("invokeSkill = %q, want empty", action.invokeSkill)
		}
		if action.submit != "/mykill-extra" {
			t.Fatalf("submit = %q, want /mykill-extra", action.submit)
		}
	})

	t.Run("similar skill names resolve exactly", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/reviewer arg", nil, []string{"review", "reviewer"})
		if action.invokeSkill != "reviewer" {
			t.Fatalf("invokeSkill = %q, want reviewer", action.invokeSkill)
		}
		if action.invokeSkillArgs != "arg" {
			t.Fatalf("invokeSkillArgs = %q, want arg", action.invokeSkillArgs)
		}
	})

	t.Run("slash-skill still works", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/skill mykill", nil, []string{"mykill"})
		if action.toggleSkill != "mykill" {
			t.Fatalf("toggleSkill = %q, want mykill", action.toggleSkill)
		}
		if action.invokeSkill != "" {
			t.Fatalf("invokeSkill = %q, want empty", action.invokeSkill)
		}
	})

	t.Run("built-in command wins over same-named skill", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/mode", nil, []string{"mode"})
		if !action.toggleMode {
			t.Fatal("toggleMode = false, want true for built-in /mode")
		}
		if action.invokeSkill != "" {
			t.Fatalf("invokeSkill = %q, want empty when a built-in command matches", action.invokeSkill)
		}
	})

	t.Run("argument command wins over same-named skill", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/skill mykill", nil, []string{"skill"})
		if action.toggleSkill != "mykill" {
			t.Fatalf("toggleSkill = %q, want mykill", action.toggleSkill)
		}
		if action.invokeSkill != "" {
			t.Fatalf("invokeSkill = %q, want empty when /skill matches first", action.invokeSkill)
		}
	})

	t.Run("argument variant wins over skill prefix", func(t *testing.T) {
		t.Parallel()
		action := parseInputWithSkills("/accent rose", nil, []string{"accent"})
		if action.setAccent != "rose" {
			t.Fatalf("setAccent = %q, want rose for built-in /accent", action.setAccent)
		}
		if action.invokeSkill != "" {
			t.Fatalf("invokeSkill = %q, want empty when a built-in variant matches", action.invokeSkill)
		}
	})
}

func TestBuildCompletionCandidatesAllowlistExcludesOneshot(t *testing.T) {
	t.Parallel()
	got := buildCompletionCandidates("/", nil, true)
	for _, c := range got {
		if c == "/oneshot" {
			t.Fatalf("candidates includes /oneshot in allowlist mode, got %#v", got)
		}
	}
	// Sanity: at least one allowlist item is present
	found := 0
	for _, c := range got {
		if c == "/exit" || c == "/thinking" || c == "/accent" ||
			c == "/accent amber" || c == "/accent rose" || c == "/accent magenta" ||
			c == "/accent violet" || c == "/accent cyan" || c == "/accent mint" ||
			c == "/accent lime" {
			found++
		}
	}
	if found == 0 {
		t.Fatalf("allowlist items absent from candidates, got %#v", got)
	}
}

func TestParseInputHandlesOneshotResumeCommand(t *testing.T) {
	t.Parallel()
	action := parseInputWithSkills("/oneshot-resume", nil, nil)
	if !action.requestOneshotResumePicker {
		t.Fatal("requestOneshotResumePicker = false, want true")
	}
	if action.submit != "" {
		t.Fatalf("submit = %q, want empty", action.submit)
	}
}

func TestParseInputHandlesTokenStatsCommand(t *testing.T) {
	t.Parallel()
	action := parseInputWithSkills("/token-stats", nil, nil)
	if !action.openTokenStats {
		t.Fatal("openTokenStats = false, want true")
	}
	if action.submit != "" {
		t.Fatalf("submit = %q, want empty", action.submit)
	}
}

func TestParseInputHandlesRecallCommand(t *testing.T) {
	t.Parallel()
	action := parseInputWithSkills("/recall", nil, nil)
	if !action.recall {
		t.Fatal("recall = false, want true")
	}
	if action.submit != "" {
		t.Fatalf("submit = %q, want empty", action.submit)
	}
}

func TestBuildCompletionCandidatesIncludesOneshotResume(t *testing.T) {
	t.Parallel()
	got := buildCompletionCandidates("/oneshot", nil, false)
	found := false
	for _, c := range got {
		if c == "/oneshot-resume" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("candidates = %#v, want /oneshot-resume included", got)
	}
}

func TestParseInputHandlesProfileCommand(t *testing.T) {
	t.Parallel()

	t.Run("with name", func(t *testing.T) {
		action := parseInputWithSkills("/profile fast", nil, nil)
		if action.switchProfile != "fast" {
			t.Fatalf("switchProfile = %q, want fast", action.switchProfile)
		}
		if action.openProfilePicker {
			t.Fatal("openProfilePicker = true, want false")
		}
	})

	t.Run("without name opens picker", func(t *testing.T) {
		action := parseInputWithSkills("/profile", nil, nil)
		if !action.openProfilePicker {
			t.Fatal("openProfilePicker = false, want true")
		}
		if action.switchProfile != "" {
			t.Fatalf("switchProfile = %q, want empty", action.switchProfile)
		}
	})
}

func TestMatchCommandPrefix(t *testing.T) {
	t.Parallel()

	t.Run("argument-taking command with args", func(t *testing.T) {
		t.Parallel()
		prefix, ok := matchCommandPrefix("/model gpt-4", nil, false)
		if !ok {
			t.Error("matchCommandPrefix should match /model gpt-4")
		}
		if prefix != "/model " {
			t.Errorf("prefix = %q, want /model ", prefix)
		}
	})

	t.Run("argument-taking command bare", func(t *testing.T) {
		t.Parallel()
		prefix, ok := matchCommandPrefix("/model", nil, false)
		if !ok {
			t.Error("matchCommandPrefix should match /model")
		}
		if prefix != "/model" {
			t.Errorf("prefix = %q, want /model", prefix)
		}
	})

	t.Run("regression test: /exitfoo should not match /exit", func(t *testing.T) {
		t.Parallel()
		_, ok := matchCommandPrefix("/exitfoo", nil, false)
		if ok {
			t.Error("matchCommandPrefix should not match /exitfoo")
		}
	})

	t.Run("bare command /exit", func(t *testing.T) {
		t.Parallel()
		prefix, ok := matchCommandPrefix("/exit", nil, false)
		if !ok {
			t.Error("matchCommandPrefix should match /exit")
		}
		if prefix != "/exit" {
			t.Errorf("prefix = %q, want /exit", prefix)
		}
	})

	t.Run("non-matching input", func(t *testing.T) {
		t.Parallel()
		_, ok := matchCommandPrefix("not a command", nil, false)
		if ok {
			t.Error("matchCommandPrefix should not match non-command text")
		}
	})
}
