//go:build windows

package builtin

import (
	"path/filepath"
	"slices"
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
			if _, ok := envLookup(env, "BASH_ENV"); ok {
				t.Errorf("BASH_ENV survived: %q", env)
			}
			if _, ok := envLookup(env, "ENV"); ok {
				t.Errorf("ENV survived: %q", env)
			}
		})
	}
}

func TestStripBashStartupVars(t *testing.T) {
	tests := []struct {
		name    string
		environ []string
		want    []string
	}{
		{
			name:    "nil when only hooks remain",
			environ: []string{`BASH_ENV=C:\hook.sh`, `ENV=C:\env.sh`},
		},
		{
			name: "nil input",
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
			if tt.want == nil && got != nil {
				t.Fatalf("result = %q, want nil to inherit the environment", got)
			}
		})
	}
}

func TestIsBlockedBashPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{`C:\Windows\System32\bash.exe`, true},
		{`c:\windows\system32\bash.exe`, true},
		{`C:/Windows/System32/bash.exe`, true},
		{`C:\Program Files\WindowsApps\Vendor.App\bash.exe`, true},
		{`C:\Program Files\windowsapps\Vendor.App\bash.exe`, true},
		{`C:\Tools\System322\bash.exe`, false},
		{`C:\Tools\MyWindowsApps\bash.exe`, false},
		{`C:\Windows\System32x\bash.exe`, false},
		{`C:\Program Files\Git\usr\bin\bash.exe`, false},
	}
	for _, tt := range tests {
		t.Run(filepath.ToSlash(tt.path), func(t *testing.T) {
			if got := isBlockedBashPath(tt.path); got != tt.want {
				t.Errorf("isBlockedBashPath(%q) = %v, want %v", tt.path, got, tt.want)
			}
		})
	}
}
