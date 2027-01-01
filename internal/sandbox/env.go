package sandbox

import (
	"runtime"
	"strconv"
	"strings"
)

// allowedEnvVars is the set of exact-match environment variable keys passed through.
var allowedEnvVars = map[string]bool{
	"PATH":            true,
	"HOME":            true,
	"TERM":            true,
	"LANG":            true,
	"TZ":              true,
	"SSH_AUTH_SOCK":   true,
	"EDITOR":          true,
	"VISUAL":          true,
	"SHELL":           true,
	"USER":            true,
	"LOGNAME":         true,
	"XDG_RUNTIME_DIR": true,

	// Proxy
	"HTTP_PROXY":  true,
	"HTTPS_PROXY": true,
	"FTP_PROXY":   true,
	"NO_PROXY":    true,
	"http_proxy":  true,
	"https_proxy": true,
	"ftp_proxy":   true,
	"no_proxy":    true,

	// TLS trust
	"SSL_CERT_FILE":       true,
	"SSL_CERT_DIR":        true,
	"CURL_CA_BUNDLE":      true,
	"REQUESTS_CA_BUNDLE":  true,
	"NODE_EXTRA_CA_CERTS": true,
	"GIT_SSL_CAINFO":      true,

	// Go
	"GOFLAGS":     true,
	"GOPROXY":     true,
	"GOPRIVATE":   true,
	"GOSUMDB":     true,
	"GONOSUMDB":   true,
	"GOTOOLCHAIN": true,
	"GOPATH":      true,
	"GOCACHE":     true,
	"GOMODCACHE":  true,

	// Rust
	"CARGO_HOME":  true,
	"RUSTUP_HOME": true,

	// Node
	"NODE_OPTIONS": true,

	// Python
	"PYTHONPATH":  true,
	"VIRTUAL_ENV": true,
	"PYENV_ROOT":  true,

	// Java
	"JAVA_HOME": true,

	// XDG
	"XDG_CONFIG_HOME": true,
	"XDG_DATA_HOME":   true,
	"XDG_CACHE_HOME":  true,
	"XDG_STATE_HOME":  true,

	// Terminal
	"COLORTERM":    true,
	"NO_COLOR":     true,
	"TERM_PROGRAM": true,
}

// windowsRuntimeEnvVars are the additional variables Windows processes need to
// work at all. Entries are upper-case because Windows env names are
// case-insensitive and every lookup folds case.
var windowsRuntimeEnvVars = map[string]bool{
	"SYSTEMROOT":           true,
	"SYSTEMDRIVE":          true,
	"WINDIR":               true,
	"COMSPEC":              true,
	"PATHEXT":              true,
	"PROGRAMDATA":          true,
	"ALLUSERSPROFILE":      true,
	"PUBLIC":               true,
	"APPDATA":              true,
	"LOCALAPPDATA":         true,
	"USERPROFILE":          true,
	"USERNAME":             true,
	"USERDOMAIN":           true,
	"COMPUTERNAME":         true,
	"HOMEDRIVE":            true,
	"HOMEPATH":             true,
	"NUMBER_OF_PROCESSORS": true,
	"OS":                   true,
	"MSYSTEM":              true,
}

// windowsRuntimeEnvPrefixes are upper-case name prefixes matching the
// ProgramFiles, CommonProgramFiles, and PROCESSOR_ families, including the
// (x86) variants.
var windowsRuntimeEnvPrefixes = []string{"PROGRAMFILES", "COMMONPROGRAMFILES", "PROCESSOR_"}

// windowsEnvVars is the Windows allowlist: the shared allowlist plus the
// Windows runtime variables, folded to upper case for case-insensitive lookup.
var windowsEnvVars = func() map[string]bool {
	m := make(map[string]bool, len(allowedEnvVars)+len(windowsRuntimeEnvVars))
	for name := range allowedEnvVars {
		m[strings.ToUpper(name)] = true
	}
	for name := range windowsRuntimeEnvVars {
		m[name] = true
	}
	return m
}()

// EnvPolicy decides which host environment variables cross the sandbox boundary.
type EnvPolicy struct {
	// PassthroughAll disables filtering entirely: the host environment is
	// passed to sandboxed processes verbatim, including credentials.
	PassthroughAll bool
	// Extra names allowed in addition to the built-in list. An entry ending in
	// "*" matches by prefix (e.g. "MYAPP_*").
	Extra []string
}

// newEnvPolicy builds an EnvPolicy from configured values, trimming
// surrounding whitespace from each Extra entry so that validation
// (internal/config's validateSandboxConfig) and matching (isAllowedName) agree
// on the same strings.
func newEnvPolicy(passthroughAll bool, extra []string) EnvPolicy {
	trimmed := make([]string, len(extra))
	for i, e := range extra {
		trimmed[i] = strings.TrimSpace(e)
	}
	return EnvPolicy{PassthroughAll: passthroughAll, Extra: trimmed}
}

// sandboxEnv adds the scoped Git settings to an already filtered environment.
// Inherited GIT_CONFIG_COUNT/GIT_CONFIG_KEY_*/GIT_CONFIG_VALUE_* entries that
// the allowlist dropped are restored unless the filtered environment already
// sets the same name, so explicit entries win, and the two sandbox defaults are
// appended above the existing count.
func sandboxEnv(env, inherited []string, scoped bool) []string {
	return sandboxEnvFor(false, env, inherited, scoped)
}

// sandboxEnvFor is sandboxEnv with the name comparison chosen by foldCase. The
// Windows MXC policy environment passes true because Windows env names are
// case-insensitive: a mixed-case inherited Git config entry is restored, an
// explicit entry wins whatever its spelling, and the generated indices start
// above the effective count, which for a duplicated name is the last value.
// One case-insensitive name can still hold several restored entries; the
// Windows policy environment normalization collapses them so the last value
// wins.
func sandboxEnvFor(foldCase bool, env, inherited []string, scoped bool) []string {
	if !scoped {
		return env
	}
	env = restoreGitConfigEntries(foldCase, env, inherited)
	count := gitConfigCount(foldCase, env)
	entries := []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(count+2), "GIT_CONFIG_KEY_" + strconv.Itoa(count) + "=gc.auto", "GIT_CONFIG_VALUE_" + strconv.Itoa(count) + "=0", "GIT_CONFIG_KEY_" + strconv.Itoa(count+1) + "=maintenance.auto", "GIT_CONFIG_VALUE_" + strconv.Itoa(count+1) + "=false"}
	return append(env, entries...)
}

// restoreGitConfigEntries appends the inherited Git config entries that the
// filtered environment dropped. A name the filtered environment already sets
// is left alone, so explicit entries win. Folding case restores every inherited
// spelling and compares against the filtered environment only, while exact
// matching restores the first inherited occurrence of a name.
func restoreGitConfigEntries(foldCase bool, env, inherited []string) []string {
	explicit := env
	for _, entry := range inherited {
		key, _, ok := strings.Cut(entry, "=")
		if !ok || !isGitConfigName(foldCase, key) {
			continue
		}
		if foldCase {
			// Every spelling joins the environment so the last inherited value
			// wins, matching how Windows resolves a duplicated name.
			if !hasEnvName(explicit, key, true) {
				env = append(env, entry)
			}
			continue
		}
		if !hasEnvName(env, key, false) {
			env = append(env, entry)
		}
	}
	return env
}

// isGitConfigName reports whether key names a Git config count, key, or value
// entry, folding case for Windows.
func isGitConfigName(foldCase bool, key string) bool {
	if foldCase {
		key = strings.ToUpper(key)
	}
	return key == "GIT_CONFIG_COUNT" || strings.HasPrefix(key, "GIT_CONFIG_KEY_") || strings.HasPrefix(key, "GIT_CONFIG_VALUE_")
}

// hasEnvName reports whether entries sets name, folding case when asked.
func hasEnvName(entries []string, name string, foldCase bool) bool {
	for _, entry := range entries {
		key, _, ok := strings.Cut(entry, "=")
		if ok && (key == name || (foldCase && strings.EqualFold(key, name))) {
			return true
		}
	}
	return false
}

// gitConfigCount returns the index the generated defaults start at: the last
// effective count on Windows, the highest count elsewhere.
func gitConfigCount(foldCase bool, env []string) int {
	if foldCase {
		return lastGitConfigCount(env)
	}
	return maxGitConfigCount(env)
}

// lastGitConfigCount returns the last GIT_CONFIG_COUNT value by
// case-insensitive name, which is the value a Windows process resolves. An
// unusable or nonpositive last value falls back to zero rather than to an
// earlier declaration the process would not resolve.
func lastGitConfigCount(env []string) int {
	count := 0
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || !strings.EqualFold(key, "GIT_CONFIG_COUNT") {
			continue
		}
		count = 0
		if n, err := strconv.Atoi(value); err == nil && n > 0 {
			count = n
		}
	}
	return count
}

// maxGitConfigCount returns the highest positive exact-case GIT_CONFIG_COUNT
// value.
func maxGitConfigCount(env []string) int {
	count := 0
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key != "GIT_CONFIG_COUNT" {
			continue
		}
		if n, err := strconv.Atoi(value); err == nil && n > count {
			count = n
		}
	}
	return count
}

// FilterEnv filters os.Environ()-style KEY=VALUE pairs through the allowlist
// for the current platform. Windows matches names and policy rules
// case-insensitively; other platforms match exactly. HOME passes through
// unchanged.
//
// A nil env means "no environment" and is returned as nil unchanged — this is
// not "inherit the host environment". Callers that want host inheritance must
// pass os.Environ() explicitly; conflating the two is what let the sandbox's
// allowlist go unenforced for every built-in tool before this was fixed.
func FilterEnv(env []string, policy EnvPolicy) []string {
	return filterEnvFor(runtime.GOOS, env, policy)
}

// filterEnvFor applies the allowlist for goos. It takes goos as a parameter so
// both platform behaviours stay testable from any host.
func filterEnvFor(goos string, env []string, p EnvPolicy) []string {
	if env == nil {
		return nil
	}
	if p.PassthroughAll {
		out := make([]string, len(env))
		copy(out, env)
		return out
	}
	foldCase := goos == "windows"
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if !isAllowedName(foldCase, key, p.Extra) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// windowsSandboxEnv applies the Windows sandbox overrides to an already
// filtered environment. TEMP and TMP point at the sandbox temp directory, the
// Go and XDG caches default to private directories under privateCache unless
// the caller binds the host cache, and interactive Git credential prompts are
// disabled. Windows env names are case-insensitive, so every lookup and
// replacement folds case while the spelling of surviving entries is preserved.
func windowsSandboxEnv(env []string, tmpDir, privateCache string, bindHostCache bool) []string {
	out := make([]string, len(env), len(env)+6)
	copy(out, env)
	out = setEnvFold(out, "TEMP", tmpDir)
	out = setEnvFold(out, "TMP", tmpDir)
	if !bindHostCache {
		if !hasEnvFold(out, "XDG_CACHE_HOME") {
			out = append(out, "XDG_CACHE_HOME="+privateCache+`\xdg`)
		}
		if !hasEnvFold(out, "GOCACHE") {
			out = append(out, "GOCACHE="+privateCache+`\go-build`)
		}
	}
	out = setEnvFold(out, "GIT_TERMINAL_PROMPT", "0")
	return setEnvFold(out, "GCM_INTERACTIVE", "never")
}

// setEnvFold removes every case variant of name and appends name=value.
func setEnvFold(env []string, name, value string) []string {
	return setEnvName(env, name, value, true)
}

// setEnvName removes every entry named name and appends name=value, folding
// case when asked so a Windows child resolves the entry Steiner set.
func setEnvName(env []string, name, value string, foldCase bool) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		key, _, ok := strings.Cut(kv, "=")
		if ok && (key == name || (foldCase && strings.EqualFold(key, name))) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, name+"="+value)
}

// hasEnvFold reports whether env holds any case variant of name.
func hasEnvFold(env []string, name string) bool {
	for _, kv := range env {
		if key, _, ok := strings.Cut(kv, "="); ok && strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// normalizeWindowsEnv keeps one entry per case-insensitive name, the last one,
// because that is the value a Windows child process resolves. The surviving
// entry keeps its spelling and value text byte for byte. Only literal names are
// compared: GIT_CONFIG_KEY_1 and GIT_CONFIG_KEY_01 are different variables and
// both survive, and entries without '=' name no variable and are kept as is.
func normalizeWindowsEnv(env []string) []string {
	last := make(map[string]int, len(env))
	for i, entry := range env {
		if name, _, ok := strings.Cut(entry, "="); ok {
			last[strings.ToUpper(name)] = i
		}
	}
	out := make([]string, 0, len(env))
	for i, entry := range env {
		name, _, ok := strings.Cut(entry, "=")
		if !ok || last[strings.ToUpper(name)] == i {
			out = append(out, entry)
		}
	}
	return out
}

// isAllowedName reports whether the env var key should be passed through,
// given the extra allowlist entries from policy. foldCase selects the Windows
// case-insensitive allowlist and rule matching.
func isAllowedName(foldCase bool, key string, extra []string) bool {
	if foldCase {
		key = strings.ToUpper(key)
	}
	members := allowedEnvVars
	if foldCase {
		members = windowsEnvVars
	}
	if members[key] {
		return true
	}
	if foldCase {
		for _, prefix := range windowsRuntimeEnvPrefixes {
			if strings.HasPrefix(key, prefix) {
				return true
			}
		}
	}
	// LC_ prefix match.
	if strings.HasPrefix(key, "LC_") {
		return true
	}
	for _, e := range extra {
		if foldCase {
			e = strings.ToUpper(e)
		}
		if prefix, ok := strings.CutSuffix(e, "*"); ok {
			if strings.HasPrefix(key, prefix) {
				return true
			}
			continue
		}
		if key == e {
			return true
		}
	}
	return false
}
