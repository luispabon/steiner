//go:build windows

package builtin

import (
	"slices"
	"strings"
	"testing"
)

func TestGitBashEnv(t *testing.T) {
	tests := []struct {
		name        string
		dirs        []string
		environ     []string
		wantMSYSTEM string
		wantPATH    string
	}{
		{
			name:        "ucrt64 preferred",
			dirs:        []string{`C:\Git\ucrt64`, `C:\Git\mingw64`},
			environ:     []string{`PATH=C:\Windows`},
			wantMSYSTEM: "UCRT64",
			wantPATH:    `C:\Git\ucrt64\bin;C:\Git\usr\bin;C:\Windows`,
		},
		{
			name:        "mingw64 when ucrt64 missing",
			dirs:        []string{`C:\Git\mingw64`},
			environ:     []string{`PATH=C:\Windows`},
			wantMSYSTEM: "MINGW64",
			wantPATH:    `C:\Git\mingw64\bin;C:\Git\usr\bin;C:\Windows`,
		},
		{
			name:        "clangarm64 last resort",
			dirs:        []string{`C:\Git\clangarm64`},
			environ:     []string{`PATH=C:\Windows`},
			wantMSYSTEM: "CLANGARM64",
			wantPATH:    `C:\Git\clangarm64\bin;C:\Git\usr\bin;C:\Windows`,
		},
		{
			name:     "no toolchain installs only usr bin",
			environ:  []string{`PATH=C:\Windows`},
			wantPATH: `C:\Git\usr\bin;C:\Windows`,
		},
		{
			name:        "missing PATH starts clean",
			dirs:        []string{`C:\Git\ucrt64`},
			environ:     []string{`KEEP=1`},
			wantMSYSTEM: "UCRT64",
			wantPATH:    `C:\Git\ucrt64\bin;C:\Git\usr\bin`,
		},
		{
			name:        "last duplicate PATH wins",
			dirs:        []string{`C:\Git\ucrt64`},
			environ:     []string{`PATH=C:\First`, `Path=C:\Last`},
			wantMSYSTEM: "UCRT64",
			wantPATH:    `C:\Git\ucrt64\bin;C:\Git\usr\bin;C:\Last`,
		},
		{
			name: "replaces existing keys case-insensitively",
			dirs: []string{`C:\Git\ucrt64`},
			environ: []string{
				`MSYSTEM=MSYS`,
				`Path=C:\Old`,
				`BASH_ENV=C:\hook.sh`,
				`bash_env=C:\hook2.sh`,
				`ENV=C:\env.sh`,
				`env=C:\env2.sh`,
				`ENVIRONMENT=keep`,
				`KEEP=1`,
			},
			wantMSYSTEM: "UCRT64",
			wantPATH:    `C:\Git\ucrt64\bin;C:\Git\usr\bin;C:\Old`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			existing := make(map[string]bool, len(tt.dirs))
			for _, dir := range tt.dirs {
				existing[dir] = true
			}
			p := newFakeWindowsProbe()
			p.existing = existing
			p.environ = tt.environ

			env := gitBashEnv(`C:\Git`, p.probe())

			gotMSYSTEM, ok := envLookup(env, "MSYSTEM")
			if tt.wantMSYSTEM == "" {
				if ok {
					t.Errorf("MSYSTEM = %q, want none", gotMSYSTEM)
				}
			} else if gotMSYSTEM != tt.wantMSYSTEM {
				t.Errorf("MSYSTEM = %q, want %q", gotMSYSTEM, tt.wantMSYSTEM)
			}
			if got, _ := envLookup(env, "PATH"); got != tt.wantPATH {
				t.Errorf("PATH = %q, want %q", got, tt.wantPATH)
			}
			if n := envKeyCount(env, "PATH"); n != 1 {
				t.Errorf("PATH entries = %d, want 1: %q", n, env)
			}
			if tt.wantMSYSTEM != "" {
				if n := envKeyCount(env, "MSYSTEM"); n != 1 {
					t.Errorf("MSYSTEM entries = %d, want 1: %q", n, env)
				}
			}
			if _, ok := envLookup(env, "BASH_ENV"); ok {
				t.Errorf("BASH_ENV survived: %q", env)
			}
			if _, ok := envLookup(env, "ENV"); ok {
				t.Errorf("ENV survived: %q", env)
			}
		})
	}
}

// envKeyCount counts entries for key, matching environment names
// case-insensitively.
func envKeyCount(env []string, key string) int {
	count := 0
	for _, entry := range env {
		name, _, found := strings.Cut(entry, "=")
		if found && strings.EqualFold(name, key) {
			count++
		}
	}
	return count
}

func TestStripBashStartupVars(t *testing.T) {
	tests := []struct {
		name    string
		environ []string
		want    []string
	}{
		{
			name:    "empty when only hooks remain",
			environ: []string{`BASH_ENV=C:\hook.sh`, `ENV=C:\env.sh`},
			want:    []string{},
		},
		{
			name: "empty for nil input",
			want: []string{},
		},
		{
			name:    "keeps unrelated entries",
			environ: []string{`BASH_ENV=C:\hook.sh`, `PATH=C:\Windows`},
			want:    []string{`PATH=C:\Windows`},
		},
		{
			name:    "matches names case-insensitively",
			environ: []string{`bash_env=x`, `env=y`, `ENVIRONMENT=z`},
			want:    []string{`ENVIRONMENT=z`},
		},
		{
			name:    "keeps entries without an equals sign",
			environ: []string{`NOEQUALS`},
			want:    []string{`NOEQUALS`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripBashStartupVars(tt.environ)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("stripBashStartupVars = %q, want %q", got, tt.want)
			}
			if got == nil {
				t.Fatal("result is nil, so bash would inherit the stripped startup vars")
			}
		})
	}
}

func TestIsBlockedBashPath(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		systemRoot string
		want       bool
	}{
		{"stub under SystemRoot", `C:\Windows\System32\bash.exe`, `C:\Windows`, true},
		{"stub matches SystemRoot case-insensitively", `c:\windows\system32\bash.exe`, `C:\WINDOWS`, true},
		{"stub with forward slashes", `C:/Windows/System32/bash.exe`, `C:\Windows`, true},
		{"stub below System32", `C:\Windows\System32\wsl\bash.exe`, `C:\Windows`, true},
		{"SystemRoot with trailing separator", `C:\Windows\System32\bash.exe`, `C:\Windows\`, true},
		{"verbatim System32 path", `\\?\C:\Windows\System32\bash.exe`, `C:\Windows`, true},
		{"device System32 path", `\??\C:\Windows\System32\bash.exe`, `C:\Windows`, true},
		{"device drive System32 path", `\\.\C:\Windows\System32\bash.exe`, `C:\Windows`, true},
		{"forward slash verbatim System32 path", `//?/C:/Windows/System32/bash.exe`, `C:\Windows`, true},
		{"forward slash device System32 path", `/??/C:/Windows/System32/bash.exe`, `C:\Windows`, true},
		{"nested device and verbatim System32 path", `\??\\\?\C:\Windows\System32\bash.exe`, `C:\Windows`, true},
		{"nested device drive and verbatim System32 path", `\\.\\\?\C:\Windows\System32\bash.exe`, `C:\Windows`, true},
		{"forward slash nested prefixes", `//./\\?//C:/Windows/System32/bash.exe`, `C:\Windows`, true},
		{"verbatim SystemRoot", `C:\Windows\System32\bash.exe`, `\\?\C:\Windows`, true},
		{"verbatim path leaving System32", `\\?\C:\Windows\System32\..\Git\usr\bin\bash.exe`, `C:\Windows`, false},
		{"verbatim safe Git path", `\\?\C:\Program Files\Git\usr\bin\bash.exe`, `C:\Windows`, false},
		{"device safe Git path", `\\.\C:\Program Files\Git\usr\bin\bash.exe`, `C:\Windows`, false},
		{"verbatim WindowsApps path", `\\?\C:\Program Files\WindowsApps\Vendor.App\bash.exe`, `C:\Windows`, true},
		{"cleaned dot-dot leaves System32", `C:\Windows\System32\..\Git\usr\bin\bash.exe`, `C:\Windows`, false},
		{"other drive System32 is not blocked", `D:\Tools\System32\bash.exe`, `C:\Windows`, false},
		{"empty SystemRoot falls back to C:\\Windows", `C:\Windows\System32\bash.exe`, ``, true},
		{"System32 prefix lookalike", `C:\Windows\System32x\bash.exe`, `C:\Windows`, false},
		{"System322 lookalike", `C:\Tools\System322\bash.exe`, `C:\Windows`, false},
		{"Windows directory without System32", `C:\Windows\bash.exe`, `C:\Windows`, false},
		{"WindowsApps component", `C:\Program Files\WindowsApps\Vendor.App\bash.exe`, `C:\Windows`, true},
		{"WindowsApps without SystemRoot", `C:\Program Files\windowsapps\Vendor.App\bash.exe`, ``, true},
		{"WindowsApps lookalike", `C:\Tools\MyWindowsApps\bash.exe`, `C:\Windows`, false},
		{"Git install", `C:\Program Files\Git\usr\bin\bash.exe`, `C:\Windows`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isBlockedBashPath(tt.path, tt.systemRoot); got != tt.want {
				t.Errorf("isBlockedBashPath(%q, %q) = %v, want %v", tt.path, tt.systemRoot, got, tt.want)
			}
		})
	}
}

func TestWindowsSystemRootFallbacks(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "SystemRoot wins over windir",
			env:  map[string]string{"SystemRoot": `C:\Windows`, "windir": `D:\WinNT`},
			want: `C:\Windows`,
		},
		{
			name: "windir when SystemRoot is empty",
			env:  map[string]string{"windir": `D:\WinNT`},
			want: `D:\WinNT`,
		},
		{
			name: "literal fallback when both are empty",
			env:  map[string]string{},
			want: `C:\Windows`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newFakeWindowsProbe()
			p.env = tt.env
			if got := windowsSystemRoot(p.probe()); got != tt.want {
				t.Errorf("windowsSystemRoot = %q, want %q", got, tt.want)
			}
		})
	}
}
