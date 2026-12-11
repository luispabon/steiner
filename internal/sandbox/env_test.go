package sandbox

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestFilterEnv_PassesAllowlisted(t *testing.T) {
	input := []string{
		"HOME=/home/realuser",
		"PATH=/usr/bin:/bin",
		"TERM=xterm-256color",
		"LANG=en_US.UTF-8",
		"TZ=UTC",
		"SSH_AUTH_SOCK=/run/user/1000/ssh-agent.sock",
		"EDITOR=vim",
		"VISUAL=vim",
		"SHELL=/bin/bash",
		"USER=luis",
		"LOGNAME=luis",
		"XDG_RUNTIME_DIR=/run/user/1000",
	}

	result := FilterEnv(input, EnvPolicy{})

	for _, want := range input {
		if !slices.Contains(result, want) {
			t.Errorf("expected %q to be present in filtered env", want)
		}
	}
}

func TestFilterEnv_BlocksSensitiveVars(t *testing.T) {
	input := []string{
		"AWS_SECRET_ACCESS_KEY=secret",
		"AWS_ACCESS_KEY_ID=key",
		"GH_TOKEN=ghp_xxx",
		"GITHUB_TOKEN=xxx",
		"OPENAI_API_KEY=sk-xxx",
		"ANTHROPIC_API_KEY=xxx",
	}

	result := FilterEnv(input, EnvPolicy{})

	for _, blocked := range input {
		if slices.Contains(result, blocked) {
			t.Errorf("expected %q to be blocked from filtered env", blocked)
		}
	}
}

func TestFilterEnv_PassesHomeUnchanged(t *testing.T) {
	input := []string{
		"HOME=/home/realuser",
		"PATH=/usr/bin",
	}

	result := FilterEnv(input, EnvPolicy{})

	if !slices.Contains(result, "HOME=/home/realuser") {
		t.Errorf("HOME should pass through unchanged, got: %v", result)
	}
}

func TestFilterEnv_PassesLCPrefix(t *testing.T) {
	input := []string{
		"LC_ALL=en_US.UTF-8",
		"LC_CTYPE=UTF-8",
		"LC_MESSAGES=en_US",
	}

	result := FilterEnv(input, EnvPolicy{})

	for _, want := range input {
		if !slices.Contains(result, want) {
			t.Errorf("expected LC_ var %q to be passed through", want)
		}
	}
}

func TestFilterEnv_NilInput(t *testing.T) {
	result := FilterEnv(nil, EnvPolicy{})
	if result != nil {
		t.Errorf("expected nil for nil input, got %v", result)
	}

	resultPassthrough := FilterEnv(nil, EnvPolicy{PassthroughAll: true})
	if resultPassthrough != nil {
		t.Errorf("expected nil for nil input even with PassthroughAll, got %v", resultPassthrough)
	}
}

func TestFilterEnv_MissingEqualsSkipped(t *testing.T) {
	input := []string{"NOEQUALS", "PATH=/usr/bin"}
	result := FilterEnv(input, EnvPolicy{})

	// NOEQUALS should be skipped, PATH should pass.
	for _, kv := range result {
		if kv == "NOEQUALS" {
			t.Error("entry without '=' should be skipped")
		}
	}
	if !slices.Contains(result, "PATH=/usr/bin") {
		t.Error("PATH should be present")
	}
}

func TestFilterEnv_ExtraAllowlist(t *testing.T) {
	tests := []struct {
		name    string
		extra   []string
		input   []string
		wantIn  []string
		wantOut []string
	}{
		{
			name:    "exact name match",
			extra:   []string{"MY_CUSTOM_VAR"},
			input:   []string{"MY_CUSTOM_VAR=value", "OTHER_VAR=x"},
			wantIn:  []string{"MY_CUSTOM_VAR=value"},
			wantOut: []string{"OTHER_VAR=x"},
		},
		{
			name:    "prefix glob match",
			extra:   []string{"MYAPP_*"},
			input:   []string{"MYAPP_FOO=1", "MYAPP_BAR=2", "OTHERAPP_FOO=3"},
			wantIn:  []string{"MYAPP_FOO=1", "MYAPP_BAR=2"},
			wantOut: []string{"OTHERAPP_FOO=3"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := FilterEnv(tt.input, EnvPolicy{Extra: tt.extra})
			for _, want := range tt.wantIn {
				if !slices.Contains(result, want) {
					t.Errorf("expected %q to be present, got %v", want, result)
				}
			}
			for _, notWant := range tt.wantOut {
				if slices.Contains(result, notWant) {
					t.Errorf("expected %q to be absent, got %v", notWant, result)
				}
			}
		})
	}
}

func TestNewEnvPolicy_TrimsExtraEntries(t *testing.T) {
	policy := newEnvPolicy(false, []string{" MY_CUSTOM_VAR ", "MYAPP_* "})

	result := FilterEnv([]string{"MY_CUSTOM_VAR=value", "MYAPP_FOO=1", "OTHER_VAR=x"}, policy)

	if !slices.Contains(result, "MY_CUSTOM_VAR=value") {
		t.Errorf("expected whitespace-padded exact entry to match after trimming, got %v", result)
	}
	if !slices.Contains(result, "MYAPP_FOO=1") {
		t.Errorf("expected whitespace-padded glob entry to match after trimming, got %v", result)
	}
	if slices.Contains(result, "OTHER_VAR=x") {
		t.Errorf("expected unrelated var to remain filtered, got %v", result)
	}
}

func TestFilterEnv_PassthroughAll(t *testing.T) {
	input := []string{
		"ANTHROPIC_API_KEY=sk-xxx",
		"GH_TOKEN=ghp_xxx",
		"RANDOM_VAR=whatever",
	}

	result := FilterEnv(input, EnvPolicy{PassthroughAll: true})

	if !slices.Equal(result, input) {
		t.Errorf("expected all vars passed through unchanged, got %v", result)
	}

	// Confirm we returned a copy, not an alias of the caller's slice.
	result[0] = "MUTATED=1"
	if input[0] != "ANTHROPIC_API_KEY=sk-xxx" {
		t.Error("FilterEnv must not alias the caller's slice under PassthroughAll")
	}
}

const (
	testWindowsTmpDir = `C:\Users\me\AppData\Local\Temp\steiner`
	testWindowsCache  = `C:\ws\.steiner\home\cache`
)

// lookupEnvFold returns the value of the last entry matching name
// case-insensitively, plus the number of matching entries.
func lookupEnvFold(env []string, name string) (string, int) {
	value, count := "", 0
	for _, kv := range env {
		if key, v, ok := strings.Cut(kv, "="); ok && strings.EqualFold(key, name) {
			value = v
			count++
		}
	}
	return value, count
}

func TestFilterEnv_WindowsRuntimeVars(t *testing.T) {
	input := []string{
		`SYSTEMROOT=C:\Windows`,
		`SystemDrive=C:`,
		`windir=C:\Windows`,
		`COMSPEC=C:\Windows\system32\cmd.exe`,
		`PATHEXT=.COM;.EXE;.BAT`,
		`ProgramFiles=C:\Program Files`,
		`ProgramFiles(x86)=C:\Program Files (x86)`,
		`CommonProgramFiles=C:\Program Files\Common Files`,
		`ProgramData=C:\ProgramData`,
		`ALLUSERSPROFILE=C:\ProgramData`,
		`PUBLIC=C:\Users\Public`,
		`APPDATA=C:\Users\me\AppData\Roaming`,
		`LOCALAPPDATA=C:\Users\me\AppData\Local`,
		`USERPROFILE=C:\Users\me`,
		`USERNAME=me`,
		`USERDOMAIN=HOST`,
		`COMPUTERNAME=HOST`,
		`HOMEDRIVE=C:`,
		`HOMEPATH=\Users\me`,
		`NUMBER_OF_PROCESSORS=8`,
		`PROCESSOR_ARCHITECTURE=AMD64`,
		`PROCESSOR_IDENTIFIER=Intel64 Family 6`,
		`OS=Windows_NT`,
		`MSYSTEM=MINGW64`,
	}

	windows := filterEnvFor("windows", input, EnvPolicy{})
	for _, want := range input {
		if !slices.Contains(windows, want) {
			t.Errorf("windows filter dropped %q, got %v", want, windows)
		}
	}
	if linux := filterEnvFor("linux", input, EnvPolicy{}); len(linux) != 0 {
		t.Errorf("linux filter passed Windows runtime vars: %v", linux)
	}
}

func TestFilterEnv_WindowsCaseInsensitiveNames(t *testing.T) {
	input := []string{
		`PATH=C:\bin;C:\Windows`,
		`Path=C:\alternate`,
		`home=C:\Users\me`,
		`HTTP_PROXY=http://proxy`,
		`http_proxy=http://proxy-lower`,
	}

	windows := filterEnvFor("windows", input, EnvPolicy{})
	if !slices.Equal(windows, input) {
		t.Errorf("windows filter changed order or spelling: got %v, want %v", windows, input)
	}

	wantLinux := []string{
		`PATH=C:\bin;C:\Windows`,
		`HTTP_PROXY=http://proxy`,
		`http_proxy=http://proxy-lower`,
	}
	if linux := filterEnvFor("linux", input, EnvPolicy{}); !slices.Equal(linux, wantLinux) {
		t.Errorf("linux filter = %v, want %v", linux, wantLinux)
	}
}

func TestFilterEnv_WindowsPolicyPatterns(t *testing.T) {
	tests := []struct {
		name        string
		extra       []string
		input       string
		wantWindows bool
		wantLinux   bool
	}{
		{
			name:        "exact rule folds case on windows",
			extra:       []string{"My_Custom"},
			input:       "MY_CUSTOM=1",
			wantWindows: true,
			wantLinux:   false,
		},
		{
			name:        "wildcard rule folds case on windows",
			extra:       []string{"Sccache_*"},
			input:       "SCCACHE_DIR=dir",
			wantWindows: true,
			wantLinux:   false,
		},
		{
			name:        "exact rule exact case on linux",
			extra:       []string{"MY_CUSTOM_VAR"},
			input:       "MY_CUSTOM_VAR=v",
			wantWindows: true,
			wantLinux:   true,
		},
		{
			name:        "wildcard rule exact case on linux",
			extra:       []string{"MYAPP_*"},
			input:       "MYAPP_FOO=1",
			wantWindows: true,
			wantLinux:   true,
		},
		{
			name:        "unmatched rule stays blocked",
			extra:       []string{"MYAPP_*"},
			input:       "OTHER_FOO=1",
			wantWindows: false,
			wantLinux:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			windows := filterEnvFor("windows", []string{tt.input}, EnvPolicy{Extra: tt.extra})
			if got := len(windows) == 1; got != tt.wantWindows {
				t.Errorf("windows filter kept %q = %v, want %v", tt.input, got, tt.wantWindows)
			}
			linux := filterEnvFor("linux", []string{tt.input}, EnvPolicy{Extra: tt.extra})
			if got := len(linux) == 1; got != tt.wantLinux {
				t.Errorf("linux filter kept %q = %v, want %v", tt.input, got, tt.wantLinux)
			}
		})
	}
}

func TestFilterEnv_WindowsNilAndPassthrough(t *testing.T) {
	if got := filterEnvFor("windows", nil, EnvPolicy{}); got != nil {
		t.Errorf("expected nil for nil input, got %v", got)
	}

	input := []string{"GH_TOKEN=ghp_xxx", `SYSTEMROOT=C:\Windows`}
	if got := filterEnvFor("windows", input, EnvPolicy{PassthroughAll: true}); !slices.Equal(got, input) {
		t.Errorf("passthrough = %v, want %v", got, input)
	}
	filtered := filterEnvFor("windows", input, EnvPolicy{})
	if len(filtered) != 1 || filtered[0] != `SYSTEMROOT=C:\Windows` {
		t.Errorf("filtered = %v, want only SYSTEMROOT", filtered)
	}
}

func TestWindowsSandboxEnv_TempOverrides(t *testing.T) {
	input := []string{
		`TEMP=C:\host\temp`,
		`temp=C:\host\temp2`,
		`Tmp=C:\host\tmp`,
		`Path=C:\bin`,
		`HOME=C:\Users\me`,
	}

	got := windowsSandboxEnv(input, testWindowsTmpDir, testWindowsCache, true)
	for _, name := range []string{"TEMP", "TMP"} {
		value, count := lookupEnvFold(got, name)
		if count != 1 {
			t.Fatalf("%s occurrences = %d, want 1 in %v", name, count, got)
		}
		if value != testWindowsTmpDir {
			t.Errorf("%s = %q, want %q", name, value, testWindowsTmpDir)
		}
	}
	for _, want := range []string{`Path=C:\bin`, `HOME=C:\Users\me`} {
		if !slices.Contains(got, want) {
			t.Errorf("expected %q to survive, got %v", want, got)
		}
	}
	if input[0] != `TEMP=C:\host\temp` {
		t.Error("windowsSandboxEnv must not mutate the caller's env")
	}
}

func TestWindowsSandboxEnv_CacheDefaults(t *testing.T) {
	tests := []struct {
		name          string
		input         []string
		bindHostCache bool
		wantXDG       string
		wantGoCache   string
	}{
		{
			name:        "defaults when absent",
			wantXDG:     testWindowsCache + `\xdg`,
			wantGoCache: testWindowsCache + `\go-build`,
		},
		{
			name:        "existing lower-case entries win",
			input:       []string{`xdg_cache_home=C:\host\xdg`, `gocache=C:\host\go-build`},
			wantXDG:     `C:\host\xdg`,
			wantGoCache: `C:\host\go-build`,
		},
		{
			name:          "bind host cache leaves cache env alone",
			bindHostCache: true,
		},
		{
			name:          "bind host cache keeps existing entries",
			input:         []string{`GOCACHE=C:\host\go-build`},
			bindHostCache: true,
			wantGoCache:   `C:\host\go-build`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := windowsSandboxEnv(tt.input, testWindowsTmpDir, testWindowsCache, tt.bindHostCache)
			for _, want := range []struct{ name, value string }{
				{"XDG_CACHE_HOME", tt.wantXDG},
				{"GOCACHE", tt.wantGoCache},
			} {
				value, count := lookupEnvFold(got, want.name)
				if want.value == "" {
					if count != 0 {
						t.Errorf("%s occurrences = %d, want 0 in %v", want.name, count, got)
					}
					continue
				}
				if count != 1 || value != want.value {
					t.Errorf("%s = %q (count %d), want %q in %v", want.name, value, count, want.value, got)
				}
			}
		})
	}
}

// envFoldCounts returns how many entries set each case-insensitive env name.
func envFoldCounts(env []string) map[string]int {
	counts := make(map[string]int, len(env))
	for _, kv := range env {
		if name, _, ok := strings.Cut(kv, "="); ok {
			counts[strings.ToUpper(name)]++
		}
	}
	return counts
}

func TestSandboxEnvFor_ScopedGitConfigCase(t *testing.T) {
	gitDefaults := func(first int) []string {
		return []string{
			"GIT_CONFIG_COUNT=" + strconv.Itoa(first+2),
			"GIT_CONFIG_KEY_" + strconv.Itoa(first) + "=gc.auto",
			"GIT_CONFIG_VALUE_" + strconv.Itoa(first) + "=0",
			"GIT_CONFIG_KEY_" + strconv.Itoa(first+1) + "=maintenance.auto",
			"GIT_CONFIG_VALUE_" + strconv.Itoa(first+1) + "=false",
		}
	}
	tests := []struct {
		name      string
		foldCase  bool
		env       []string
		inherited []string
		want      []string
	}{
		{
			// The default filter drops every Git config entry, so Windows must
			// restore them by case-insensitive name and read the count the same way.
			name:     "windows restores mixed-case entries above the folded count",
			foldCase: true,
			env:      []string{`PATH=C:\bin`},
			inherited: []string{
				`PATH=C:\bin`,
				`Git_Config_Count=1`,
				`git_config_key_0=user.name`,
				`Git_Config_Value_0=me`,
			},
			want: append([]string{
				`PATH=C:\bin`,
				`Git_Config_Count=1`,
				`git_config_key_0=user.name`,
				`Git_Config_Value_0=me`,
			}, gitDefaults(1)...),
		},
		{
			// Pass-through keeps the mixed-case entries; the generated indices
			// must still start above the count they declare.
			name:     "windows passthrough counts every spelling",
			foldCase: true,
			env: []string{
				`git_config_count=2`,
				`GIT_CONFIG_KEY_0=core.pager`,
				`GIT_CONFIG_VALUE_0=less`,
				`git_config_key_1=user.name`,
				`GIT_CONFIG_VALUE_1=me`,
			},
			inherited: []string{
				`git_config_count=2`,
				`GIT_CONFIG_KEY_0=core.pager`,
				`GIT_CONFIG_VALUE_0=less`,
				`git_config_key_1=user.name`,
				`GIT_CONFIG_VALUE_1=me`,
			},
			want: append([]string{
				`git_config_count=2`,
				`GIT_CONFIG_KEY_0=core.pager`,
				`GIT_CONFIG_VALUE_0=less`,
				`git_config_key_1=user.name`,
				`GIT_CONFIG_VALUE_1=me`,
			}, gitDefaults(2)...),
		},
		{
			name:      "windows explicit entry wins over another spelling",
			foldCase:  true,
			env:       []string{`GIT_CONFIG_COUNT=1`, `PATH=C:\bin`},
			inherited: []string{`git_config_count=9`, `Git_Config_Key_0=user.name`},
			want: append([]string{
				`GIT_CONFIG_COUNT=1`,
				`PATH=C:\bin`,
				`Git_Config_Key_0=user.name`,
			}, gitDefaults(1)...),
		},
		{
			// Restoring every inherited spelling lets the policy-env
			// normalization keep the last one, as Windows resolves the name.
			name:      "windows restores every inherited spelling",
			foldCase:  true,
			env:       []string{},
			inherited: []string{`GIT_CONFIG_COUNT=1`, `git_config_count=2`},
			want:      append([]string{`GIT_CONFIG_COUNT=1`, `git_config_count=2`}, gitDefaults(2)...),
		},
		{
			// The environment already holds both spellings, so nothing is
			// restored; the generated indices follow the last value, not the
			// highest, so a stale high count cannot leave a gap.
			name:      "windows uses the last effective count when it decreases",
			foldCase:  true,
			env:       []string{`GIT_CONFIG_COUNT=5`, `git_config_count=1`},
			inherited: []string{`GIT_CONFIG_COUNT=5`, `git_config_count=1`},
			want:      append([]string{`GIT_CONFIG_COUNT=5`, `git_config_count=1`}, gitDefaults(1)...),
		},
		{
			name:      "windows recovers decreasing duplicates and uses the last count",
			foldCase:  true,
			env:       []string{`PATH=C:\bin`},
			inherited: []string{`PATH=C:\bin`, `GIT_CONFIG_COUNT=5`, `git_config_count=1`},
			want: append([]string{
				`PATH=C:\bin`,
				`GIT_CONFIG_COUNT=5`,
				`git_config_count=1`,
			}, gitDefaults(1)...),
		},
		{
			name:      "windows falls back to zero for an unusable last count",
			foldCase:  true,
			env:       []string{},
			inherited: []string{`GIT_CONFIG_COUNT=5`, `git_config_count=oops`},
			want:      append([]string{`GIT_CONFIG_COUNT=5`, `git_config_count=oops`}, gitDefaults(0)...),
		},
		{
			name:      "windows falls back to zero for a nonpositive last count",
			foldCase:  true,
			env:       []string{},
			inherited: []string{`GIT_CONFIG_COUNT=5`, `git_config_count=0`},
			want:      append([]string{`GIT_CONFIG_COUNT=5`, `git_config_count=0`}, gitDefaults(0)...),
		},
		{
			// Linux keeps exact matching and the highest declared count, and
			// restores only the first inherited occurrence of an exact name.
			name:      "linux keeps the highest exact count",
			foldCase:  false,
			env:       []string{},
			inherited: []string{`GIT_CONFIG_COUNT=5`, `GIT_CONFIG_COUNT=1`},
			want:      append([]string{`GIT_CONFIG_COUNT=5`}, gitDefaults(5)...),
		},
		{
			name:     "linux stays case-sensitive",
			foldCase: false,
			env:      []string{`PATH=/bin`},
			inherited: []string{
				`PATH=/bin`,
				`Git_Config_Count=4`,
				`git_config_key_0=user.name`,
				`GIT_CONFIG_COUNT=1`,
			},
			want: append([]string{`PATH=/bin`, `GIT_CONFIG_COUNT=1`}, gitDefaults(1)...),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sandboxEnvFor(tt.foldCase, tt.env, tt.inherited, true); !slices.Equal(got, tt.want) {
				t.Errorf("sandboxEnvFor = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSandboxEnvFor_UnscopedIgnoresGitConfig(t *testing.T) {
	env := []string{`PATH=C:\bin`}
	inherited := []string{`Git_Config_Count=1`, `git_config_key_0=user.name`}
	for _, foldCase := range []bool{false, true} {
		if got := sandboxEnvFor(foldCase, env, inherited, false); !slices.Equal(got, env) {
			t.Errorf("unscoped sandboxEnvFor(foldCase=%v) = %q, want %q", foldCase, got, env)
		}
	}
}

// TestSandboxEnvFor_WindowsAllowlistedGitConfig drives the mixed-case entries
// through the Windows filter first, so both the explicit allowlist and
// pass-through reach the scoped additions the same way they do in production.
func TestSandboxEnvFor_WindowsAllowlistedGitConfig(t *testing.T) {
	inherited := []string{
		`PATH=C:\bin`,
		`Git_Config_Count=2`,
		`git_config_key_0=core.pager`,
		`GIT_CONFIG_VALUE_0=less`,
		`git_config_key_1=user.name`,
		`Git_Config_Value_1=me`,
	}
	allowed := filterEnvFor("windows", inherited, EnvPolicy{Extra: []string{"GIT_CONFIG_*"}})
	if len(allowed) != len(inherited) {
		t.Fatalf("explicit allowlist dropped entries: %q", allowed)
	}
	env := normalizeWindowsEnv(sandboxEnvFor(true, allowed, inherited, true))
	value, count := lookupEnvFold(env, "GIT_CONFIG_COUNT")
	if count != 1 || value != "4" {
		t.Errorf("GIT_CONFIG_COUNT = %q (count %d), want 4 once in %q", value, count, env)
	}
	for name, want := range map[string]string{
		"GIT_CONFIG_KEY_0":   "core.pager",
		"GIT_CONFIG_VALUE_0": "less",
		"GIT_CONFIG_KEY_1":   "user.name",
		"GIT_CONFIG_VALUE_1": "me",
		"GIT_CONFIG_KEY_2":   "gc.auto",
		"GIT_CONFIG_VALUE_2": "0",
		"GIT_CONFIG_KEY_3":   "maintenance.auto",
		"GIT_CONFIG_VALUE_3": "false",
	} {
		if got, n := lookupEnvFold(env, name); n != 1 || got != want {
			t.Errorf("%s = %q (count %d), want %q once in %q", name, got, n, want, env)
		}
	}
}

func TestSandboxEnvFor_WindowsEffectiveCount(t *testing.T) {
	// A later lower count must win over an earlier higher one, whether the
	// duplicates arrive through the filter or are recovered from the host.
	inherited := []string{`GIT_CONFIG_COUNT=5`, `git_config_count=1`}
	for _, tt := range []struct {
		name     string
		filtered []string
	}{
		{name: "passed through", filtered: slices.Clone(inherited)},
		{name: "recovered", filtered: []string{`PATH=C:\bin`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := normalizeWindowsEnv(sandboxEnvFor(true, tt.filtered, inherited, true))
			if got, count := lookupEnvFold(env, "GIT_CONFIG_COUNT"); count != 1 || got != "3" {
				t.Fatalf("GIT_CONFIG_COUNT = %q (count %d), want 3 once in %q", got, count, env)
			}
			for name, want := range map[string]string{
				"GIT_CONFIG_KEY_1":   "gc.auto",
				"GIT_CONFIG_VALUE_1": "0",
				"GIT_CONFIG_KEY_2":   "maintenance.auto",
				"GIT_CONFIG_VALUE_2": "false",
			} {
				if got, count := lookupEnvFold(env, name); count != 1 || got != want {
					t.Errorf("%s = %q (count %d), want %q in %q", name, got, count, want, env)
				}
			}
			for _, name := range []string{"GIT_CONFIG_KEY_5", "GIT_CONFIG_VALUE_5", "GIT_CONFIG_KEY_6", "GIT_CONFIG_VALUE_6"} {
				if _, count := lookupEnvFold(env, name); count != 0 {
					t.Errorf("stale %s survived in %q", name, env)
				}
			}
		})
	}
}

func TestNormalizeWindowsEnv(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		want []string
	}{
		{
			name: "last value wins and keeps its spelling",
			env:  []string{`Path=C:\bin`, `PATH=C:\Windows`, `Path=C:\final`},
			want: []string{`Path=C:\final`},
		},
		{
			name: "surviving entries keep their order",
			env:  []string{`A=1`, `b=2`, `a=3`, `C=4`},
			want: []string{`b=2`, `a=3`, `C=4`},
		},
		{
			name: "special names are compared literally",
			env:  []string{`GIT_CONFIG_KEY_1=one`, `GIT_CONFIG_KEY_01=two`, `git_config_key_1=three`},
			want: []string{`GIT_CONFIG_KEY_01=two`, `git_config_key_1=three`},
		},
		{
			name: "value text is preserved",
			env:  []string{`TEMP=C:\x y\z`, `temp=C:\x y\z `},
			want: []string{`temp=C:\x y\z `},
		},
		{
			name: "entries without a name are kept",
			env:  []string{`NOEQUALS`, `NOEQUALS`, `A=1`},
			want: []string{`NOEQUALS`, `NOEQUALS`, `A=1`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := slices.Clone(tt.env)
			got := normalizeWindowsEnv(tt.env)
			if !slices.Equal(got, tt.want) {
				t.Errorf("normalizeWindowsEnv = %q, want %q", got, tt.want)
			}
			if !slices.Equal(tt.env, input) {
				t.Errorf("normalizeWindowsEnv mutated its input: %q, want %q", tt.env, input)
			}
		})
	}
}

func TestWindowsSandboxEnv_ForcesGitPrompts(t *testing.T) {
	input := []string{
		`git_terminal_prompt=1`,
		`GCM_INTERACTIVE=always`,
		`GIT_TERMINAL_PROMPT=1`,
	}

	got := windowsSandboxEnv(input, testWindowsTmpDir, testWindowsCache, false)
	for _, want := range []struct{ name, value string }{
		{"GIT_TERMINAL_PROMPT", "0"},
		{"GCM_INTERACTIVE", "never"},
	} {
		value, count := lookupEnvFold(got, want.name)
		if count != 1 || value != want.value {
			t.Errorf("%s = %q (count %d), want %q in %v", want.name, value, count, want.value, got)
		}
	}
}
