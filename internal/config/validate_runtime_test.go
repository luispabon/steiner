package config

import (
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestValidateToolsConfigReservedNames(t *testing.T) {
	builtinNames := ReservedToolNames()
	validTool := ToolConfig{Exec: "/bin/true", Timeout: MustDuration("30s")}

	tests := []struct {
		name    string
		tools   map[string]ToolConfig
		wantErr []string
	}{
		{
			name: "each built-in name is rejected",
			tools: func() map[string]ToolConfig {
				m := make(map[string]ToolConfig, len(builtinNames))
				for _, n := range builtinNames {
					m[n] = validTool
				}
				return m
			}(),
			wantErr: func() []string {
				var msgs []string
				for _, n := range builtinNames {
					msgs = append(msgs, fmt.Sprintf("tools[%q]: name is reserved by a built-in tool", n))
				}
				return msgs
			}(),
		},
		{
			name:  "custom name is accepted",
			tools: map[string]ToolConfig{"my_tool": validTool},
		},
		{
			name:  "name of a removed built-in is accepted",
			tools: map[string]ToolConfig{"display_file": validTool},
		},
		{
			name:    "empty exec still reported",
			tools:   map[string]ToolConfig{"my_tool": {Timeout: MustDuration("30s")}},
			wantErr: []string{`tools["my_tool"].exec is required`},
		},
		{
			name:    "zero timeout still reported",
			tools:   map[string]ToolConfig{"my_tool": {Exec: "/bin/true"}},
			wantErr: []string{`tools["my_tool"].timeout must be greater than zero`},
		},
		{
			name:  "reserved name with missing exec and timeout reports all",
			tools: map[string]ToolConfig{"bash": {}},
			wantErr: []string{
				`tools["bash"]: name is reserved by a built-in tool`,
				`tools["bash"].exec is required`,
				`tools["bash"].timeout must be greater than zero`,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var problems validationProblems
			validateToolsConfig(&problems, tt.tools)
			// Map iteration order is unspecified, so compare sorted.
			sort.Strings(problems.messages)
			want := append([]string(nil), tt.wantErr...)
			sort.Strings(want)
			if !reflect.DeepEqual(problems.messages, want) {
				t.Fatalf("validateToolsConfig() problems = %v, want %v", problems.messages, want)
			}
		})
	}
}

func TestValidateSubAgentConfigMinimumMaxTurns(t *testing.T) {
	for maxTurns := 1; maxTurns < MinSubAgentMaxTurns; maxTurns++ {
		t.Run(fmt.Sprintf("max_turns_%d", maxTurns), func(t *testing.T) {
			var problems validationProblems
			validateSubAgentConfig(&problems, SubAgentConfig{
				Enabled:            true,
				MaxParallel:        1,
				MaxTurns:           maxTurns,
				MaxTokens:          1,
				MaxFollowUps:       1,
				OrchestrationLevel: OrchestrationLevelStandard,
			})
			if !containsProblem(problems, fmt.Sprintf("sub_agent.max_turns must be at least %d when enabled", MinSubAgentMaxTurns)) {
				t.Fatalf("validateSubAgentConfig() problems = %v, want minimum max_turns error", problems.messages)
			}
		})
	}
}

func containsProblem(problems validationProblems, want string) bool {
	for _, problem := range problems.messages {
		if problem == want {
			return true
		}
	}
	return false
}

func TestValidateSubAgentConfigOrchestrationLevel(t *testing.T) {
	tests := []struct {
		name    string
		cfg     SubAgentConfig
		wantErr bool
	}{
		{
			name:    "valid standard with enabled true",
			cfg:     SubAgentConfig{Enabled: true, OrchestrationLevel: OrchestrationLevelStandard, MaxParallel: 1, MaxTurns: 1, MaxTokens: 1, MaxFollowUps: 1},
			wantErr: false,
		},
		{
			name:    "valid low with enabled true",
			cfg:     SubAgentConfig{Enabled: true, OrchestrationLevel: OrchestrationLevelLow, MaxParallel: 1, MaxTurns: 1, MaxTokens: 1, MaxFollowUps: 1},
			wantErr: false,
		},
		{
			name:    "valid standard with enabled false",
			cfg:     SubAgentConfig{Enabled: false, OrchestrationLevel: OrchestrationLevelStandard, MaxParallel: 1},
			wantErr: false,
		},
		{
			name:    "invalid empty string with enabled true",
			cfg:     SubAgentConfig{Enabled: true, OrchestrationLevel: "", MaxParallel: 1, MaxTurns: 1, MaxTokens: 1, MaxFollowUps: 1},
			wantErr: true,
		},
		{
			name:    "invalid empty string with enabled false",
			cfg:     SubAgentConfig{Enabled: false, OrchestrationLevel: "", MaxParallel: 1},
			wantErr: true,
		},
		{
			name:    "invalid off with enabled true",
			cfg:     SubAgentConfig{Enabled: true, OrchestrationLevel: "off", MaxParallel: 1, MaxTurns: 1, MaxTokens: 1, MaxFollowUps: 1},
			wantErr: true,
		},
		{
			name:    "invalid off with enabled false",
			cfg:     SubAgentConfig{Enabled: false, OrchestrationLevel: "off", MaxParallel: 1},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var problems validationProblems
			validateSubAgentConfig(&problems, tt.cfg)
			hasErr := false
			for _, p := range problems.messages {
				if strings.Contains(p, "orchestration_level") {
					hasErr = true
					break
				}
			}
			if hasErr != tt.wantErr {
				t.Fatalf("validateSubAgentConfig() found error = %v, want %v; problems = %v", hasErr, tt.wantErr, problems.messages)
			}
		})
	}
}
