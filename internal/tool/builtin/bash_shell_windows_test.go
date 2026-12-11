//go:build windows

package builtin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fakeWindowsProbe is an in-memory stand-in for the host lookups the Windows
// resolver performs.
type fakeWindowsProbe struct {
	existing      map[string]bool
	dirs          map[string]bool
	gitExe        string
	env           map[string]string
	environ       []string
	registry      map[registryHive]string
	registryErr   map[registryHive]error
	registryCalls []registryHive
}

func newFakeWindowsProbe(existing ...string) *fakeWindowsProbe {
	p := &fakeWindowsProbe{
		existing:    make(map[string]bool, len(existing)),
		dirs:        map[string]bool{},
		env:         map[string]string{},
		registry:    map[registryHive]string{},
		registryErr: map[registryHive]error{},
	}
	p.add(existing...)
	return p
}

func (p *fakeWindowsProbe) add(paths ...string) {
	for _, path := range paths {
		p.existing[path] = true
	}
}

func (p *fakeWindowsProbe) probe() bashProbe {
	return bashProbe{
		stat: func(path string) error {
			if p.dirs[path] {
				return errBashPathDirectory
			}
			if p.existing[path] {
				return nil
			}
			return fs.ErrNotExist
		},
		statExists: func(path string) error {
			if p.existing[path] || p.dirs[path] {
				return nil
			}
			return fs.ErrNotExist
		},
		lookPath: func(file string) (string, error) {
			if p.gitExe != "" && file == "git.exe" {
				return p.gitExe, nil
			}
			return "", fs.ErrNotExist
		},
		registryRoot: func(hive registryHive) (string, error) {
			p.registryCalls = append(p.registryCalls, hive)
			if err := p.registryErr[hive]; err != nil {
				return "", err
			}
			value, ok := p.registry[hive]
			if !ok {
				return "", fs.ErrNotExist
			}
			return value, nil
		},
		getenv:  func(key string) string { return p.env[key] },
		environ: p.environ,
	}
}

// envLookup returns the last value for key, the one os/exec keeps, matching
// environment names case-insensitively.
func envLookup(env []string, key string) (string, bool) {
	value, found := "", false
	for _, entry := range env {
		name, entryValue, hasEqual := strings.Cut(entry, "=")
		if hasEqual && strings.EqualFold(name, key) {
			value, found = entryValue, true
		}
	}
	return value, found
}

func TestResolvePlatformBashLaunchWindowsRegistry(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Git\usr\bin\bash.exe`, `C:\Git\ucrt64`)
	p.registry[registryLocalMachine] = `C:\Git`

	launch, err := resolvePlatformBashLaunch("", p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if launch.Path != `C:\Git\usr\bin\bash.exe` {
		t.Errorf("Path = %q", launch.Path)
	}
	if want := []string{"--norc", "--noprofile"}; !slices.Equal(launch.Args, want) {
		t.Errorf("Args = %q, want %q", launch.Args, want)
	}
	if got, _ := envLookup(launch.Env, "MSYSTEM"); got != "UCRT64" {
		t.Errorf("MSYSTEM = %q, want UCRT64", got)
	}
	if want := []registryHive{registryLocalMachine, registryCurrentUser}; !slices.Equal(p.registryCalls, want) {
		t.Errorf("registry order = %v, want %v", p.registryCalls, want)
	}
}

func TestResolvePlatformBashLaunchWindowsRegistryPrecedence(t *testing.T) {
	tests := []struct {
		name    string
		machine string
		user    string
		want    string
	}{
		{
			name:    "local machine wins over current user",
			machine: `C:\GitMachine`,
			user:    `C:\GitUser`,
			want:    `C:\GitMachine\usr\bin\bash.exe`,
		},
		{
			name:    "current user used when machine root has no bash",
			machine: `C:\Empty`,
			user:    `C:\GitUser`,
			want:    `C:\GitUser\usr\bin\bash.exe`,
		},
		{
			name: "current user used when machine key is missing",
			user: `C:\GitUser`,
			want: `C:\GitUser\usr\bin\bash.exe`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newFakeWindowsProbe(`C:\GitMachine\usr\bin\bash.exe`, `C:\GitUser\usr\bin\bash.exe`)
			if tt.machine != "" {
				p.registry[registryLocalMachine] = tt.machine
			} else {
				p.registryErr[registryLocalMachine] = fs.ErrNotExist
			}
			if tt.user != "" {
				p.registry[registryCurrentUser] = tt.user
			}
			launch, err := resolvePlatformBashLaunch("", p.probe())
			if err != nil {
				t.Fatalf("resolvePlatformBashLaunch: %v", err)
			}
			if launch.Path != tt.want {
				t.Errorf("Path = %q, want %q", launch.Path, tt.want)
			}
		})
	}
}

func TestResolvePlatformBashLaunchWindowsGitOnPath(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Program Files\Git\usr\bin\bash.exe`)
	p.gitExe = `C:\Program Files\Git\cmd\git.exe`

	launch, err := resolvePlatformBashLaunch("", p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if launch.Path != `C:\Program Files\Git\usr\bin\bash.exe` {
		t.Errorf("Path = %q", launch.Path)
	}
}

func TestResolvePlatformBashLaunchWindowsStandardLocations(t *testing.T) {
	tests := []struct {
		name string
		env  map[string]string
		bash string
	}{
		{
			name: "ProgramFiles",
			env:  map[string]string{"ProgramFiles": `C:\Program Files`},
			bash: `C:\Program Files\Git\usr\bin\bash.exe`,
		},
		{
			name: "ProgramFiles(x86)",
			env:  map[string]string{"ProgramFiles(x86)": `C:\Program Files (x86)`},
			bash: `C:\Program Files (x86)\Git\usr\bin\bash.exe`,
		},
		{
			name: "LOCALAPPDATA",
			env:  map[string]string{"LOCALAPPDATA": `C:\Users\me\AppData\Local`},
			bash: `C:\Users\me\AppData\Local\Programs\Git\usr\bin\bash.exe`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newFakeWindowsProbe(tt.bash)
			p.env = tt.env
			launch, err := resolvePlatformBashLaunch("", p.probe())
			if err != nil {
				t.Fatalf("resolvePlatformBashLaunch: %v", err)
			}
			if launch.Path != tt.bash {
				t.Errorf("Path = %q, want %q", launch.Path, tt.bash)
			}
		})
	}
}

func TestResolvePlatformBashLaunchWindowsSkipsUnsafeRoots(t *testing.T) {
	tests := []struct {
		name     string
		bash     string
		registry string
		gitExe   string
		env      map[string]string
	}{
		{
			name:     "registry WindowsApps root",
			bash:     `C:\Program Files\WindowsApps\Git\usr\bin\bash.exe`,
			registry: `C:\Program Files\WindowsApps\Git`,
		},
		{
			name:     "registry System32 root",
			bash:     `C:\Windows\System32\usr\bin\bash.exe`,
			registry: `C:\Windows\System32`,
			env:      map[string]string{"SystemRoot": `C:\Windows`},
		},
		{
			name:     "nested prefixed registry System32 root",
			bash:     `\??\\\?\C:\Windows\System32\usr\bin\bash.exe`,
			registry: `\??\\\?\C:\Windows\System32`,
			env:      map[string]string{"SystemRoot": `C:\Windows`},
		},
		{
			name:     "registry System32 root matches SystemRoot case-insensitively",
			bash:     `C:\Windows\System32\usr\bin\bash.exe`,
			registry: `C:\Windows\System32`,
			env:      map[string]string{"SystemRoot": `c:\WINDOWS\`},
		},
		{
			name:     "registry System32 root with windir fallback",
			bash:     `C:\Windows\System32\usr\bin\bash.exe`,
			registry: `C:\Windows\System32`,
			env:      map[string]string{"windir": `C:\Windows`},
		},
		{
			name:     "registry System32 root with literal fallback",
			bash:     `C:\Windows\System32\usr\bin\bash.exe`,
			registry: `C:\Windows\System32`,
		},
		{
			name:   "PATH git under WindowsApps",
			bash:   `C:\Program Files\WindowsApps\Vendor.App\usr\bin\bash.exe`,
			gitExe: `C:\Program Files\WindowsApps\Vendor.App\cmd\git.exe`,
		},
		{
			name: "ProgramFiles WindowsApps root",
			bash: `C:\Program Files\WindowsApps\Git\usr\bin\bash.exe`,
			env:  map[string]string{"ProgramFiles": `C:\Program Files\WindowsApps`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := newFakeWindowsProbe(tt.bash)
			p.registry[registryLocalMachine] = tt.registry
			p.gitExe = tt.gitExe
			p.env = tt.env
			_, err := resolvePlatformBashLaunch("", p.probe())
			if !errors.Is(err, errBashNotFound) {
				t.Fatalf("error = %v, want %v", err, errBashNotFound)
			}
		})
	}
}

func TestResolvePlatformBashLaunchWindowsAllowsCleanedRootOutsideSystem32(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Windows\Git\usr\bin\bash.exe`)
	p.registry[registryLocalMachine] = `C:\Windows\System32\..\Git`
	p.env = map[string]string{"SystemRoot": `C:\Windows`}

	launch, err := resolvePlatformBashLaunch("", p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if launch.Path != `C:\Windows\Git\usr\bin\bash.exe` {
		t.Errorf("Path = %q", launch.Path)
	}
}

func TestResolvePlatformBashLaunchWindowsVerbatimGitRoot(t *testing.T) {
	p := newFakeWindowsProbe(`\\?\C:\Git\usr\bin\bash.exe`)
	p.registry[registryLocalMachine] = `\\?\C:\Git`

	launch, err := resolvePlatformBashLaunch("", p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if launch.Path != `\\?\C:\Git\usr\bin\bash.exe` {
		t.Errorf("Path = %q", launch.Path)
	}
}

func TestResolvePlatformBashLaunchWindowsNoBash(t *testing.T) {
	p := newFakeWindowsProbe()
	p.env = map[string]string{"ProgramFiles": ``, "ProgramFiles(x86)": ``, "LOCALAPPDATA": ``}
	_, err := resolvePlatformBashLaunch("", p.probe())
	want := "no bash found: install Git for Windows (https://git-scm.com/download/win) or set shell.bash_path in your steiner config"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestResolvePlatformBashLaunchWindowsIgnoresBareBinLayout(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Git\bin\bash.exe`)
	p.registry[registryLocalMachine] = `C:\Git`
	_, err := resolvePlatformBashLaunch("", p.probe())
	if !errors.Is(err, errBashNotFound) {
		t.Fatalf("error = %v, want %v", err, errBashNotFound)
	}
}

func TestResolvePlatformBashLaunchWindowsOverrideRemapsBinToUsrBin(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Git\bin\bash.exe`, `C:\Git\usr\bin\bash.exe`, `C:\Git\mingw64`)

	launch, err := resolvePlatformBashLaunch(`C:\Git\bin\bash.exe`, p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if launch.Path != `C:\Git\usr\bin\bash.exe` {
		t.Errorf("Path = %q, want remapped usr\\bin copy", launch.Path)
	}
	if got, _ := envLookup(launch.Env, "MSYSTEM"); got != "MINGW64" {
		t.Errorf("MSYSTEM = %q, want MINGW64", got)
	}
}

func TestResolvePlatformBashLaunchWindowsPrefixedOverrideRemapsBinToUsrBin(t *testing.T) {
	override := `\\?\C:\Git\bin\bash.exe`
	p := newFakeWindowsProbe(override, `\\?\C:\Git\usr\bin\bash.exe`, `\\?\C:\Git\mingw64`)
	p.environ = []string{`Path=C:\Windows`, `BASH_ENV=C:\hook.sh`, `ENV=C:\env.sh`, `KEEP=1`}

	launch, err := resolvePlatformBashLaunch(override, p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if want := `\\?\C:\Git\usr\bin\bash.exe`; launch.Path != want {
		t.Errorf("Path = %q, want %q", launch.Path, want)
	}
	if got, _ := envLookup(launch.Env, "MSYSTEM"); got != "MINGW64" {
		t.Errorf("MSYSTEM = %q, want MINGW64", got)
	}
	if got, _ := envLookup(launch.Env, "PATH"); got != `\\?\C:\Git\mingw64\bin;\\?\C:\Git\usr\bin;C:\Windows` {
		t.Errorf("PATH = %q", got)
	}
	if got, ok := envLookup(launch.Env, "KEEP"); !ok || got != "1" {
		t.Errorf("KEEP = %q, %v; want 1, true", got, ok)
	}
	if _, ok := envLookup(launch.Env, "BASH_ENV"); ok {
		t.Errorf("BASH_ENV survived: %q", launch.Env)
	}
	if _, ok := envLookup(launch.Env, "ENV"); ok {
		t.Errorf("ENV survived: %q", launch.Env)
	}
}

func TestResolvePlatformBashLaunchWindowsOverrideKeepsCustomBinLayout(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Tools\bin\bash.exe`)
	p.environ = []string{`PATH=C:\Windows`, `BASH_ENV=C:\hook.sh`}

	launch, err := resolvePlatformBashLaunch(`C:\Tools\bin\bash.exe`, p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if launch.Path != `C:\Tools\bin\bash.exe` {
		t.Errorf("Path = %q, want the custom path", launch.Path)
	}
	if want := []string{`PATH=C:\Windows`}; !slices.Equal(launch.Env, want) {
		t.Errorf("Env = %q, want %q", launch.Env, want)
	}
}

func TestResolvePlatformBashLaunchWindowsOverrideRecognizesUsrBin(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Git\usr\bin\bash.exe`, `C:\Git\ucrt64`)

	launch, err := resolvePlatformBashLaunch(`C:\Git\usr\bin\bash.exe`, p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if got, _ := envLookup(launch.Env, "PATH"); got != `C:\Git\ucrt64\bin;C:\Git\usr\bin` {
		t.Errorf("PATH = %q", got)
	}
}

func TestResolvePlatformBashLaunchWindowsOverrideMissing(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Git\usr\bin\bash.exe`)
	p.registry[registryLocalMachine] = `C:\Git`

	_, err := resolvePlatformBashLaunch(`C:\nope\bash.exe`, p.probe())
	want := fmt.Sprintf("bash not found at %q (shell.bash_path)", `C:\nope\bash.exe`)
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestResolvePlatformBashLaunchWindowsOverrideDirectory(t *testing.T) {
	override := `C:\Tools\bash.exe`
	p := newFakeWindowsProbe()
	p.dirs[override] = true

	_, err := resolvePlatformBashLaunch(override, p.probe())
	want := fmt.Sprintf("bash not found at %q (shell.bash_path): is a directory", override)
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestResolvePlatformBashLaunchWindowsOverrideBlocked(t *testing.T) {
	tests := []struct {
		name     string
		override string
	}{
		{
			name:     "System32 stub",
			override: `C:\Windows\System32\bash.exe`,
		},
		{
			name:     "System32 stub lowercase",
			override: `c:\windows\system32\bash.exe`,
		},
		{
			name:     "verbatim System32 stub",
			override: `\\?\C:\Windows\System32\bash.exe`,
		},
		{
			name:     "WindowsApps alias",
			override: `C:\Users\me\AppData\Local\Microsoft\WindowsApps\bash.exe`,
		},
		{
			name:     "forward slash prefixed System32 stub",
			override: `//?/C:/Windows/System32/bash.exe`,
		},
		{
			name:     "nested prefixed System32 stub",
			override: `\??\\\?\C:\Windows\System32\bash.exe`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A discoverable Git install proves a rejected override never falls back.
			p := newFakeWindowsProbe(`C:\Git\usr\bin\bash.exe`, tt.override)
			p.registry[registryLocalMachine] = `C:\Git`
			p.env = map[string]string{"SystemRoot": `C:\Windows`}
			_, err := resolvePlatformBashLaunch(tt.override, p.probe())
			if err == nil {
				t.Fatal("resolvePlatformBashLaunch succeeded, want a rejection")
			}
			for _, want := range []string{fmt.Sprintf("%q", tt.override), "System32 or WindowsApps", "Git for Windows"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %q, want it to contain %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "not found") {
				t.Errorf("error = %q, want no \"not found\" for a rejected path", err)
			}
			if len(p.registryCalls) != 0 {
				t.Errorf("registry consulted on blocked override: %v", p.registryCalls)
			}
		})
	}
}

func TestResolvePlatformBashLaunchWindowsOverrideMissingBinPath(t *testing.T) {
	// The usr\bin copy must never rescue a missing override.
	p := newFakeWindowsProbe(`C:\Git\usr\bin\bash.exe`)

	_, err := resolvePlatformBashLaunch(`C:\Git\bin\bash.exe`, p.probe())
	want := fmt.Sprintf("bash not found at %q (shell.bash_path)", `C:\Git\bin\bash.exe`)
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestResolvePlatformBashLaunchWindowsOverrideKeepsEmptyEnvExplicit(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Tools\bash.exe`)
	p.environ = []string{`BASH_ENV=C:\hook.sh`, `ENV=C:\env.sh`}

	launch, err := resolvePlatformBashLaunch(`C:\Tools\bash.exe`, p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if launch.Env == nil {
		t.Fatal("Env is nil, so bash would inherit BASH_ENV and ENV")
	}
	if len(launch.Env) != 0 {
		t.Errorf("Env = %q, want empty", launch.Env)
	}
}

func TestResolvePlatformBashLaunchWindowsGitWalkUpFromMingw64(t *testing.T) {
	p := newFakeWindowsProbe(`C:\Git\usr\bin\bash.exe`, `C:\Git\mingw64`)
	p.gitExe = `C:\Git\mingw64\bin\git.exe`

	launch, err := resolvePlatformBashLaunch("", p.probe())
	if err != nil {
		t.Fatalf("resolvePlatformBashLaunch: %v", err)
	}
	if launch.Path != `C:\Git\usr\bin\bash.exe` {
		t.Errorf("Path = %q, want the Git root usr\\bin copy", launch.Path)
	}
	if got, _ := envLookup(launch.Env, "MSYSTEM"); got != "MINGW64" {
		t.Errorf("MSYSTEM = %q, want MINGW64", got)
	}
}

func TestResolveBashLaunchWindowsReadsRealFilesystem(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bash.exe")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write fake bash: %v", err)
	}
	launch, err := resolveBashLaunch(path)
	if err != nil {
		t.Fatalf("resolveBashLaunch: %v", err)
	}
	if launch.Path != path {
		t.Errorf("Path = %q, want %q", launch.Path, path)
	}
	if launch.Env == nil {
		t.Error("Env is nil, want the host environment minus startup hooks")
	}
}

// writeFakeGitBash lays out root\usr\bin\bash.exe under a temp dir and returns
// the root and the bash path.
func writeFakeGitBash(t *testing.T) (root, bashPath string) {
	t.Helper()
	root = t.TempDir()
	bashPath = filepath.Join(root, "usr", "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(bashPath), 0o700); err != nil {
		t.Fatalf("create usr\\bin: %v", err)
	}
	if err := os.WriteFile(bashPath, nil, 0o600); err != nil {
		t.Fatalf("write fake bash: %v", err)
	}
	return root, bashPath
}

func TestResolveBashLaunchInfoWindowsGitRoot(t *testing.T) {
	root, bashPath := writeFakeGitBash(t)

	info, err := ResolveBashLaunchInfo(bashPath)
	if err != nil {
		t.Fatalf("ResolveBashLaunchInfo: %v", err)
	}
	if info.Path != bashPath {
		t.Errorf("Path = %q, want %q", info.Path, bashPath)
	}
	if info.GitRoot != root {
		t.Errorf("GitRoot = %q, want %q", info.GitRoot, root)
	}
}

func TestResolveBashLaunchInfoWindowsRemapsBinToUsrBin(t *testing.T) {
	root, usrBin := writeFakeGitBash(t)
	binPath := filepath.Join(root, "bin", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(binPath), 0o700); err != nil {
		t.Fatalf("create bin: %v", err)
	}
	if err := os.WriteFile(binPath, nil, 0o600); err != nil {
		t.Fatalf("write fake bin bash: %v", err)
	}

	info, err := ResolveBashLaunchInfo(binPath)
	if err != nil {
		t.Fatalf("ResolveBashLaunchInfo: %v", err)
	}
	if info.Path != usrBin {
		t.Errorf("Path = %q, want the remapped %q", info.Path, usrBin)
	}
	if info.GitRoot != root {
		t.Errorf("GitRoot = %q, want %q", info.GitRoot, root)
	}
}

func TestResolveBashLaunchInfoWindowsNoGitRoot(t *testing.T) {
	bashPath := filepath.Join(t.TempDir(), "tools", "bash.exe")
	if err := os.MkdirAll(filepath.Dir(bashPath), 0o700); err != nil {
		t.Fatalf("create tools dir: %v", err)
	}
	if err := os.WriteFile(bashPath, nil, 0o600); err != nil {
		t.Fatalf("write fake bash: %v", err)
	}

	info, err := ResolveBashLaunchInfo(bashPath)
	if err != nil {
		t.Fatalf("ResolveBashLaunchInfo: %v", err)
	}
	if info.Path != bashPath {
		t.Errorf("Path = %q, want %q", info.Path, bashPath)
	}
	if info.GitRoot != "" {
		t.Errorf("GitRoot = %q, want empty without a Git layout", info.GitRoot)
	}
}

func TestResolveBashLaunchInfoWindowsInvalidOverrideIsNotAbsence(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent", "bash.exe")

	info, err := ResolveBashLaunchInfo(missing)
	if err == nil {
		t.Fatal("ResolveBashLaunchInfo of a missing override succeeded")
	}
	if errors.Is(err, errBashNotFound) {
		t.Fatalf("error = %v, want a shell.bash_path error, not absence", err)
	}
	if want := fmt.Sprintf("bash not found at %q (shell.bash_path)", missing); err.Error() != want {
		t.Errorf("error = %v, want %q", err, want)
	}
	if info != (BashLaunchInfo{}) {
		t.Errorf("info = %+v, want zero on error", info)
	}
}

func TestResolveBashLaunchInfoWindowsDirectoryOverrideIdentity(t *testing.T) {
	_, err := ResolveBashLaunchInfo(t.TempDir())
	if !errors.Is(err, errBashPathDirectory) {
		t.Fatalf("error = %v, want errBashPathDirectory identity", err)
	}
}
