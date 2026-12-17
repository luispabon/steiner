package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

// testSandbox builds an enabled Sandbox rooted in a temp dir with a real
// session tmp dir under it, matching how runtimes create one.
func testSandbox(t *testing.T, cfg config.SandboxConfig) *Sandbox {
	t.Helper()
	root := t.TempDir()
	tmpDir := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp", "session")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		t.Fatalf("mkdir sandbox tmp: %v", err)
	}
	return New(cfg, config.PermissionsConfig{}, root, root, "/home/user", tmpDir)
}

func TestWrapCommand_Disabled(t *testing.T) {
	cfg := config.SandboxConfig{Enabled: false}
	s := New(cfg, config.PermissionsConfig{}, "/workspace", "/workspace", "/home/user", "/tmp/sandbox-tmp")

	original := exec.CommandContext(context.Background(), "echo", "hello")
	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if wrapped != original {
		t.Error("expected WrapCommand to return original cmd unchanged when sandbox disabled")
	}
}

func TestWrapCommandMode_Disabled(t *testing.T) {
	cfg := config.SandboxConfig{Enabled: false}
	s := New(cfg, config.PermissionsConfig{}, "/workspace", "/workspace", "/home/user", "/tmp/sandbox-tmp")

	original := exec.CommandContext(context.Background(), "echo", "hello")
	wrapped, err := s.WrapCommandMode(original, true)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if wrapped != original {
		t.Error("expected WrapCommandMode to return original cmd unchanged when sandbox disabled, even with readOnlyProject=true")
	}
}

func TestWrapCommandMode_False_MatchesWrapCommand(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	cfg := config.SandboxConfig{Enabled: true}
	s := testSandbox(t, cfg)

	original := exec.CommandContext(context.Background(), "/usr/bin/env", "FOO=bar")

	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}
	wrappedMode, err := s.WrapCommandMode(exec.CommandContext(context.Background(), "/usr/bin/env", "FOO=bar"), false)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if wrapped.Path != wrappedMode.Path {
		t.Errorf("Path mismatch: WrapCommand=%q, WrapCommandMode(false)=%q", wrapped.Path, wrappedMode.Path)
	}
	if len(wrapped.Args) != len(wrappedMode.Args) {
		t.Errorf("Args length mismatch: WrapCommand=%d, WrapCommandMode(false)=%d", len(wrapped.Args), len(wrappedMode.Args))
	}
	for i := range wrapped.Args {
		if wrapped.Args[i] != wrappedMode.Args[i] {
			t.Errorf("Args[%d] mismatch: WrapCommand=%q, WrapCommandMode(false)=%q", i, wrapped.Args[i], wrappedMode.Args[i])
		}
	}
}

func TestWrapCommandMode_True_CreatesSteinerdDir(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	cfg := config.SandboxConfig{Enabled: true}
	root := t.TempDir()
	s := New(cfg, config.PermissionsConfig{}, root, root, "/home/user", "/tmp/sandbox-tmp")

	original := exec.CommandContext(context.Background(), "echo", "hello")
	wrapped, err := s.WrapCommandMode(original, true)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if wrapped == original {
		t.Fatal("expected wrapping when sandbox enabled and readOnlyProject=true")
	}

	for _, dir := range config.PlanModeWritableDirs() {
		path := filepath.Join(root, filepath.FromSlash(dir))
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected %s directory to be created: %v", dir, err)
		}
		if !containsSeq(wrapped.Args, "--bind", path, path) {
			t.Errorf("expected --bind %s %s in args: %v", path, path, wrapped.Args)
		}
	}

	if !containsSeq(wrapped.Args, "--ro-bind", root, root) {
		t.Errorf("expected --ro-bind %s %s in args: %v", root, root, wrapped.Args)
	}
}

func TestEnsurePlanModeDirs_DoesNotFollowSymlinkedSteiner(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	mustSymlink(t, external, filepath.Join(root, ".steiner"))

	ensurePlanModeDirs(root)

	if _, err := os.Stat(filepath.Join(external, "plans")); !os.IsNotExist(err) {
		t.Fatalf("expected no external plans directory, got err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(external, "security")); !os.IsNotExist(err) {
		t.Fatalf("expected no external security directory, got err=%v", err)
	}
}

func TestEnsurePlanModeDirs_DoesNotFollowSymlinkedLeaf(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".steiner"), 0o755); err != nil {
		t.Fatalf("mkdir .steiner: %v", err)
	}
	external := t.TempDir()
	mustSymlink(t, external, filepath.Join(root, ".steiner", "plans"))

	ensurePlanModeDirs(root)

	if _, err := os.Stat(filepath.Join(external, "plans")); !os.IsNotExist(err) {
		t.Fatalf("expected no directory below external target, got err=%v", err)
	}
	if info, err := os.Lstat(filepath.Join(root, ".steiner", "plans")); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("expected plans symlink to remain unchanged, info=%v err=%v", info, err)
	}
	if info, err := os.Lstat(filepath.Join(root, ".steiner", "security")); err != nil || !info.IsDir() {
		t.Fatalf("expected security directory to be created, info=%v err=%v", info, err)
	}
}

func TestEnsureDirectoryPath_DoesNotFollowSymlink(t *testing.T) {
	root := t.TempDir()
	external := t.TempDir()
	mustSymlink(t, external, filepath.Join(root, ".steiner"))
	if err := EnsureDirectoryPath(root, filepath.Join(root, ".steiner", "home")); err == nil {
		t.Fatal("expected symlinked .steiner to be rejected")
	}
	if _, err := os.Stat(filepath.Join(external, "home")); !os.IsNotExist(err) {
		t.Fatalf("expected no external home directory, got err=%v", err)
	}
}

func TestEnsureDirectoryPath_CreatesNormalPath(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp")
	if err := EnsureDirectoryPath(root, path); err != nil {
		t.Fatalf("EnsureDirectoryPath: %v", err)
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		t.Fatalf("expected directory, info=%v err=%v", info, err)
	}
}

func TestEnsurePlanModeDirs_CreatesNormalDirs(t *testing.T) {
	root := t.TempDir()
	ensurePlanModeDirs(root)

	for _, dir := range config.PlanModeWritableDirs() {
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			t.Errorf("expected normal plan directory %s, info=%v err=%v", dir, info, err)
		}
	}
}

func TestEnsurePlanModeDir_HandlesEEXISTWithoutWarning(t *testing.T) {
	// Each race leaves a winner at path. Both the bare fs.ErrExist sentinel and
	// the real *fs.PathError os.Mkdir returns are exercised, so the errors.Is
	// check sees the production error shape.
	races := []struct {
		name   string
		occupy func(t *testing.T, path string)
		want   bool
	}{
		{
			name: "directory wins race",
			occupy: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatalf("mkdir race winner: %v", err)
				}
			},
			want: true,
		},
		{
			name: "non-directory wins race",
			occupy: func(t *testing.T, path string) {
				t.Helper()
				if err := os.WriteFile(path, nil, 0o644); err != nil {
					t.Fatalf("write race winner: %v", err)
				}
			},
			// Silence matches the top-level Lstat path, which also returns
			// false without warning for a non-directory leaf.
			want: false,
		},
		{
			name: "symlink wins race",
			occupy: func(t *testing.T, path string) {
				t.Helper()
				mustSymlink(t, t.TempDir(), path)
			},
			want: false,
		},
	}
	errorShapes := []struct {
		name    string
		wrapped bool
	}{
		{name: "bare sentinel"},
		{name: "wrapped mkdir error", wrapped: true},
	}

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	for _, race := range races {
		for _, shape := range errorShapes {
			t.Run(race.name+"/"+shape.name, func(t *testing.T) {
				logs.Reset()
				path := filepath.Join(t.TempDir(), ".steiner")
				race.occupy(t, path)
				mkdir := func(string, fs.FileMode) error { return fs.ErrExist }
				if shape.wrapped {
					mkdir = func(path string, mode fs.FileMode) error {
						err := os.Mkdir(path, mode)
						if !errors.Is(err, fs.ErrExist) {
							t.Fatalf("mkdir over race winner: err = %v, want error wrapping fs.ErrExist", err)
						}
						return err
					}
				}
				if got := ensurePlanModeDir(path, mkdir); got != race.want {
					t.Errorf("ensurePlanModeDir = %v, want %v", got, race.want)
				}
				if logs.Len() != 0 {
					t.Errorf("logs = %v, want no warning for an EEXIST race", decodeSlogRecords(t, &logs))
				}
			})
		}
	}
}

func TestEnsurePlanModeDirs_WarnsWhenMkdirFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("directory permissions do not block mkdir on windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory permission checks")
	}
	root := t.TempDir()
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatalf("chmod root: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	steinerPath := filepath.Join(root, ".steiner")
	probeErr := os.Mkdir(steinerPath, 0o755)
	if probeErr == nil {
		_ = os.Chmod(root, 0o755)
		_ = os.Remove(steinerPath)
		t.Skip("filesystem does not enforce directory permissions")
	}

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	ensurePlanModeDirs(root)

	records := decodeSlogRecords(t, &logs)
	if len(records) != 1 {
		t.Fatalf("log records = %v, want exactly one WARN record", records)
	}
	record := records[0]
	if record["level"] != "WARN" {
		t.Errorf("level = %v, want WARN", record["level"])
	}
	if record["msg"] != "cannot create plan mode directory" {
		t.Errorf("msg = %v, want cannot create plan mode directory", record["msg"])
	}
	if record["path"] != steinerPath {
		t.Errorf("path = %v, want %s", record["path"], steinerPath)
	}
	if record["error"] != probeErr.Error() {
		t.Errorf("error = %v, want %s", record["error"], probeErr.Error())
	}
}

func decodeSlogRecords(t *testing.T, logs *bytes.Buffer) []map[string]any {
	t.Helper()
	decoder := json.NewDecoder(logs)
	var records []map[string]any
	for {
		var record map[string]any
		err := decoder.Decode(&record)
		if errors.Is(err, io.EOF) {
			return records
		}
		if err != nil {
			t.Fatalf("decode slog record: %v", err)
		}
		records = append(records, record)
	}
}

func TestWrapCommand_Enabled_WrapsCommand(t *testing.T) {
	requireLinuxSandbox(t)
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	cfg := config.SandboxConfig{Enabled: true}
	s := testSandbox(t, cfg)

	original := exec.CommandContext(context.Background(), "/usr/bin/env", "FOO=bar")
	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if wrapped == original {
		t.Fatal("expected a new wrapped cmd when sandbox enabled and bwrap present")
	}
	if wrapped.Path != "/usr/bin/bwrap" {
		t.Errorf("wrapped.Path = %q, want %q", wrapped.Path, "/usr/bin/bwrap")
	}
	if len(wrapped.Args) == 0 || wrapped.Args[0] != "bwrap" {
		t.Errorf("wrapped.Args[0] = %q, want \"bwrap\"", wrapped.Args[0])
	}

	if !containsSeq(wrapped.Args, "--bind", s.TmpDir(), "/tmp") {
		t.Errorf("expected --bind %s /tmp in args: %v", s.TmpDir(), wrapped.Args)
	}
	lastSep := -1
	for i, a := range wrapped.Args {
		if a == "--" {
			lastSep = i
		}
	}
	if lastSep < 0 {
		t.Fatal(`expected "--" separator in wrapped args`)
	}

	tail := wrapped.Args[lastSep+1:]
	if len(tail) == 0 || tail[0] != "/usr/bin/env" {
		t.Errorf("expected original command after separator, got %v", tail)
	}
}

func TestWrapCommand_HostMountsFromConfig(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	cfg := config.SandboxConfig{
		Enabled: true,
		HostMounts: []config.HostMount{
			{Path: "/data/rw", Mode: "rw"},
			{Path: "/data/ro", Mode: "ro"},
		},
	}
	s := testSandbox(t, cfg)

	original := exec.CommandContext(context.Background(), "echo", "hello")
	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if !containsSeq(wrapped.Args, "--bind", "/data/rw", "/data/rw") {
		t.Errorf("expected --bind /data/rw /data/rw in args: %v", wrapped.Args)
	}
	if !containsSeq(wrapped.Args, "--ro-bind", "/data/ro", "/data/ro") {
		t.Errorf("expected --ro-bind /data/ro /data/ro in args: %v", wrapped.Args)
	}
}

func TestWrapCommand_Enabled_InheritsStreams(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	cfg := config.SandboxConfig{Enabled: true}
	s := testSandbox(t, cfg)

	original := exec.CommandContext(context.Background(), "ls")
	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if wrapped.Stdin != original.Stdin {
		t.Error("Stdin not inherited")
	}
	if wrapped.Stdout != original.Stdout {
		t.Error("Stdout not inherited")
	}
	if wrapped.Stderr != original.Stderr {
		t.Error("Stderr not inherited")
	}
	if wrapped.Dir != "" {
		t.Errorf("Dir = %q, want empty string (CWD handled by --chdir)", wrapped.Dir)
	}
}

func TestWrapCommand_AppendsSSHOverlayFiles(t *testing.T) {
	rootFile, err := os.CreateTemp(t.TempDir(), "overlay-*")
	if err != nil {
		t.Fatalf("create root overlay file: %v", err)
	}
	t.Cleanup(func() { _ = rootFile.Close() })
	includeFile, err := os.CreateTemp(t.TempDir(), "overlay-*")
	if err != nil {
		t.Fatalf("create included overlay file: %v", err)
	}
	t.Cleanup(func() { _ = includeFile.Close() })

	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(path string, childFDBase int) (*sshOverlay, error) {
		if path != sshSystemConfigPath {
			t.Fatalf("prepare path = %q, want %q", path, sshSystemConfigPath)
		}
		if childFDBase != 4 {
			t.Fatalf("childFDBase = %d, want 4", childFDBase)
		}
		return &sshOverlay{
			bwrapArgs: []string{
				"--ro-bind-data", "4", "/etc/ssh/ssh_config",
				"--ro-bind-data", "5", "/etc/ssh/ssh_config.d/10-main.conf",
			},
			memfds: []*os.File{rootFile, includeFile},
		}, nil
	})
	defer restore()

	cfg := config.SandboxConfig{Enabled: true}
	s := testSandbox(t, cfg)

	original := exec.CommandContext(context.Background(), "ssh", "example.com")
	original.ExtraFiles = []*os.File{os.Stdout}

	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if len(wrapped.ExtraFiles) != 3 {
		t.Fatalf("extra files len = %d, want 3", len(wrapped.ExtraFiles))
	}
	if wrapped.ExtraFiles[0] != os.Stdout {
		t.Fatalf("original extra file not preserved at fd 3: %#v", wrapped.ExtraFiles)
	}
	if wrapped.ExtraFiles[1] != rootFile || wrapped.ExtraFiles[2] != includeFile {
		t.Fatalf("overlay files not appended after original ExtraFiles: %#v", wrapped.ExtraFiles)
	}
	if !containsSeq(wrapped.Args, "--ro-bind-data", "4", "/etc/ssh/ssh_config") {
		t.Fatalf("expected root overlay args, got %v", wrapped.Args)
	}
	if !containsSeq(wrapped.Args, "--ro-bind-data", "5", "/etc/ssh/ssh_config.d/10-main.conf") {
		t.Fatalf("expected included overlay args, got %v", wrapped.Args)
	}
}

func TestWrapCommand_OverlayFailureFallsBack(t *testing.T) {
	memfd, err := os.CreateTemp(t.TempDir(), "overlay-*")
	if err != nil {
		t.Fatalf("create temp overlay file: %v", err)
	}

	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return &sshOverlay{memfds: []*os.File{memfd}}, errors.New("memfd unavailable")
	})
	defer restore()

	cfg := config.SandboxConfig{Enabled: true}
	s := testSandbox(t, cfg)

	original := exec.CommandContext(context.Background(), "echo", "hello")
	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if wrapped == original {
		t.Fatal("expected sandbox wrapping to continue after overlay failure")
	}
	if len(wrapped.ExtraFiles) != 0 {
		t.Fatalf("expected no overlay files after failure, got %d", len(wrapped.ExtraFiles))
	}
	// ssh_overlay_other.go's Close is a no-op, so only Linux releases the memfd.
	closeErr := memfd.Close()
	if runtime.GOOS == "linux" && closeErr == nil {
		t.Fatal("expected failed overlay memfd to be closed")
	}
}

func TestWrapCommandMode_NilEnv_DoesNotInheritUnfiltered(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	t.Setenv("STEINER_TEST_FAKE_TOKEN", "x")

	cfg := config.SandboxConfig{Enabled: true}
	s := testSandbox(t, cfg)

	original := exec.CommandContext(context.Background(), "echo", "hello")
	wrapped, err := s.WrapCommandMode(original, false)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	if wrapped.Env == nil {
		t.Fatal("expected wrapped.Env to be non-nil: nil cmd.Env must be treated as inheriting the host environment before filtering")
	}
	for _, kv := range wrapped.Env {
		if kv == "STEINER_TEST_FAKE_TOKEN=x" {
			t.Fatalf("wrapped.Env leaked unfiltered host var: %v", wrapped.Env)
		}
	}
	// Windows spells the variable Path and sandboxEnv matches keys exactly, so
	// only Linux hosts carry an allowlisted PATH= entry to assert.
	if runtime.GOOS == "linux" {
		found := false
		for _, kv := range wrapped.Env {
			if strings.HasPrefix(kv, "PATH=") {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("expected an allowlisted PATH= entry in wrapped.Env, got %v", wrapped.Env)
		}
	}
}

func TestWrapCommandMode_NilEnv_PassthroughAll(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	t.Setenv("STEINER_TEST_FAKE_TOKEN", "x")

	cfg := config.SandboxConfig{Enabled: true, EnvPassthroughAll: true}
	s := testSandbox(t, cfg)

	original := exec.CommandContext(context.Background(), "echo", "hello")
	wrapped, err := s.WrapCommandMode(original, false)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	found := false
	for _, kv := range wrapped.Env {
		if kv == "STEINER_TEST_FAKE_TOKEN=x" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected EnvPassthroughAll to keep STEINER_TEST_FAKE_TOKEN, got %v", wrapped.Env)
	}
}

func TestWrapCommandModeEnv_AppendsExtraEnvLast(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	s := testSandbox(t, config.SandboxConfig{Enabled: true})
	cmd := exec.CommandContext(context.Background(), "echo", "hello")
	cmd.Env = []string{"PATH=/bin", "STEINER_TEST_SECRET=host", "EXTRA=host"}
	extraEnv := []string{"MCP_SERVER_TOKEN=server", "EXTRA=server"}
	wrapped, err := s.WrapCommandModeEnv(cmd, false, extraEnv)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}
	for _, kv := range wrapped.Env {
		if kv == "STEINER_TEST_SECRET=host" {
			t.Fatalf("wrapped.Env leaked a filtered host var: %v", wrapped.Env)
		}
	}
	if got := wrapped.Env[len(wrapped.Env)-len(extraEnv):]; !slices.Equal(got, extraEnv) {
		t.Errorf("caller entries are not last: %q, want %q", got, extraEnv)
	}
}

func TestWrapCommandModeEnv_DisabledReturnsOriginal(t *testing.T) {
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, "/w", "/w", "/h", "/t")
	cmd := exec.CommandContext(context.Background(), "echo")
	got, err := s.WrapCommandModeEnv(cmd, false, []string{"X=1"})
	if err != nil || got != cmd {
		t.Errorf("disabled sandbox: got (%v, %v), want the original command and nil error", got, err)
	}
}

func TestWrapCommandModeEnv_DisabledAppendsExtrasLast(t *testing.T) {
	t.Setenv("STEINER_TEST_INHERITED", "host")
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, "/w", "/w", "/h", "/t")

	t.Run("nil env inherits os.Environ", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), "echo")
		extras := []string{"MCP_TOKEN=server", "STEINER_TEST_INHERITED=server"}
		got, err := s.WrapCommandModeEnv(cmd, false, extras)
		if err != nil {
			t.Fatalf("wrap command: %v", err)
		}
		if got != cmd {
			t.Error("disabled sandbox must return the original command")
		}
		inherited := os.Environ()
		if len(got.Env) != len(inherited)+len(extras) {
			t.Fatalf("Env length = %d, want %d", len(got.Env), len(inherited)+len(extras))
		}
		if !slices.Equal(got.Env[:len(inherited)], inherited) {
			t.Error("Env does not start with the inherited environment")
		}
		if tail := got.Env[len(inherited):]; !slices.Equal(tail, extras) {
			t.Errorf("caller entries are not last: %q, want %q", tail, extras)
		}
	})

	t.Run("explicit empty env holds extras only", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), "echo")
		cmd.Env = []string{}
		extras := []string{"MCP_TOKEN=server"}
		got, err := s.WrapCommandModeEnv(cmd, false, extras)
		if err != nil {
			t.Fatalf("wrap command: %v", err)
		}
		if got != cmd {
			t.Error("disabled sandbox must return the original command")
		}
		if !slices.Equal(got.Env, extras) {
			t.Errorf("Env = %q, want the caller entries only %q", got.Env, extras)
		}
	})

	t.Run("populated env kept unfiltered", func(t *testing.T) {
		base := []string{"PATH=/bin", "STEINER_TEST_SECRET=host", "EXTRA=host"}
		extras := []string{"MCP_TOKEN=server", "EXTRA=server"}
		cmd := exec.CommandContext(context.Background(), "echo")
		cmd.Env = slices.Clone(base)
		got, err := s.WrapCommandModeEnv(cmd, false, extras)
		if err != nil {
			t.Fatalf("wrap command: %v", err)
		}
		want := append(slices.Clone(base), extras...)
		if !slices.Equal(got.Env, want) {
			t.Errorf("Env = %q, want unfiltered base with caller entries last %q", got.Env, want)
		}
	})
}

// TestWrapCommandModeEnv_DisabledNilEnvFollowsCmdDir pins the nil-Env base: it
// must be cmd.Environ(), so a set Dir still gets os/exec's PWD adjustment on
// POSIX, while Windows and Plan 9 pass the inherited PWD through untouched.
func TestWrapCommandModeEnv_DisabledNilEnvFollowsCmdDir(t *testing.T) {
	t.Setenv("PWD", "/inherited-pwd")
	dir := t.TempDir()
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, "/w", "/w", "/h", "/t")
	cmd := exec.CommandContext(context.Background(), "echo")
	cmd.Dir = dir
	extras := []string{"MCP_TOKEN=server"}
	want := append(cmd.Environ(), extras...)

	got, err := s.WrapCommandModeEnv(cmd, false, extras)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}
	if got != cmd {
		t.Error("disabled sandbox must return the original command")
	}
	if !slices.Equal(got.Env, want) {
		t.Errorf("Env = %q, want cmd.Environ() with caller entries last %q", got.Env, want)
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		if !slices.Contains(got.Env, "PWD=/inherited-pwd") {
			t.Errorf("Env = %q, want the inherited PWD entry unchanged", got.Env)
		}
		return
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("abs dir: %v", err)
	}
	wantPWD := "PWD=" + absDir
	if slices.Contains(got.Env, "PWD=/inherited-pwd") {
		t.Errorf("Env kept the inherited PWD, want it replaced by %q: %q", wantPWD, got.Env)
	}
	count := 0
	for _, kv := range got.Env {
		if kv == wantPWD {
			count++
		}
	}
	if count != 1 {
		t.Errorf("%q appears %d times, want once: %q", wantPWD, count, got.Env)
	}
}

func TestWrapCommandModeEnv_DisabledNoExtrasLeavesEnvAlone(t *testing.T) {
	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, "/w", "/w", "/h", "/t")
	envs := []struct {
		name string
		env  []string
	}{
		{name: "nil env", env: nil},
		{name: "explicit empty env", env: []string{}},
		{name: "populated env", env: []string{"PATH=/bin", "STEINER_TEST_SECRET=host"}},
	}
	extras := []struct {
		name     string
		extraEnv []string
	}{
		{name: "nil extras", extraEnv: nil},
		{name: "empty extras", extraEnv: []string{}},
	}
	for _, env := range envs {
		for _, extra := range extras {
			t.Run(env.name+"/"+extra.name, func(t *testing.T) {
				cmd := exec.CommandContext(context.Background(), "echo")
				cmd.Env = env.env
				got, err := s.WrapCommandModeEnv(cmd, false, extra.extraEnv)
				if err != nil {
					t.Fatalf("wrap command: %v", err)
				}
				if got != cmd {
					t.Error("disabled sandbox must return the original command")
				}
				if (got.Env == nil) != (env.env == nil) {
					t.Errorf("Env nilness changed: got %v, want %v", got.Env, env.env)
				}
				if !slices.Equal(got.Env, env.env) {
					t.Errorf("Env = %q, want %q", got.Env, env.env)
				}
			})
		}
	}
}

// TestAppendExtraEnv pins the disabled-sandbox environment merge directly: a
// nil Env starts from cmd.Environ, a populated Env is copied so the caller's
// backing array stays untouched, extras stay unfiltered and last, and empty
// extras are a no-op.
func TestAppendExtraEnv(t *testing.T) {
	t.Run("nil env gets cmd.Environ plus extras", func(t *testing.T) {
		cmd := exec.CommandContext(context.Background(), "echo")
		extras := []string{"MCP_TOKEN=server", "EXTRA=server"}
		want := append(cmd.Environ(), extras...)
		appendExtraEnv(cmd, extras)
		if !slices.Equal(cmd.Env, want) {
			t.Errorf("Env = %q, want %q", cmd.Env, want)
		}
		if tail := cmd.Env[len(cmd.Env)-len(extras):]; !slices.Equal(tail, extras) {
			t.Errorf("caller entries are not last: %q, want %q", tail, extras)
		}
	})

	t.Run("populated env is copied and caller backing array untouched", func(t *testing.T) {
		backing := []string{"PATH=/bin", "EXTRA=host", "SENTINEL=1", "SENTINEL=2"}
		base := backing[:2]
		cmd := exec.CommandContext(context.Background(), "echo")
		cmd.Env = base
		extras := []string{"EXTRA=server", "MCP_TOKEN=server"}
		appendExtraEnv(cmd, extras)
		if backing[2] != "SENTINEL=1" || backing[3] != "SENTINEL=2" {
			t.Errorf("caller backing array was overwritten: %q", backing)
		}
		want := []string{"PATH=/bin", "EXTRA=host", "EXTRA=server", "MCP_TOKEN=server"}
		if !slices.Equal(cmd.Env, want) {
			t.Errorf("Env = %q, want unfiltered base with caller entries last %q", cmd.Env, want)
		}
	})

	t.Run("empty extras leave Env untouched", func(t *testing.T) {
		for _, extras := range [][]string{nil, {}} {
			cmd := exec.CommandContext(context.Background(), "echo")
			appendExtraEnv(cmd, extras)
			if cmd.Env != nil {
				t.Errorf("nil Env was replaced with %q", cmd.Env)
			}
		}
		base := []string{"PATH=/bin"}
		cmd := exec.CommandContext(context.Background(), "echo")
		cmd.Env = base
		appendExtraEnv(cmd, []string{})
		if len(cmd.Env) != 1 || &cmd.Env[0] != &base[0] {
			t.Errorf("Env = %q, want the caller's slice unchanged", cmd.Env)
		}
	})
}

// bwrap integration tests must be run from an unsandboxed host shell
// (sandbox.enabled: false or plain terminal) to exercise real namespace creation.
func TestWrapCommand_NilEnv_Integration_HostVarNotVisibleInSandbox(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap integration only runs on Linux")
	}
	if _, err := exec.LookPath("bwrap"); err != nil {
		t.Skip("bwrap not installed")
	}
	if err := PrereqCheck(); err != nil {
		t.Skipf("bwrap unusable in this environment: %v", err)
	}

	t.Setenv("STEINER_TEST_FAKE_TOKEN", "x")

	root := t.TempDir()
	cfg := config.SandboxConfig{Enabled: true}
	s := New(cfg, config.PermissionsConfig{}, root, root, t.TempDir(), t.TempDir())
	if err := s.EnsureHome(); err != nil {
		t.Fatalf("ensure sandbox home: %v", err)
	}

	original := exec.CommandContext(context.Background(), "env")
	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}

	out, err := wrapped.CombinedOutput()
	if err != nil {
		t.Fatalf("sandboxed env failed: %v\n%s", err, out)
	}
	if strings.Contains(string(out), "STEINER_TEST_FAKE_TOKEN") {
		t.Fatalf("sandboxed env leaked host var: %s", out)
	}
}

func TestWrapCommand_AllowsGitCommitInWorktreeSubdir(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap integration only runs on Linux")
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not installed")
	}
	if err := PrereqCheck(); err != nil {
		t.Skipf("bwrap unusable in this environment: %v", err)
	}
	gitPath, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}

	repoRoot := t.TempDir()
	runGit := func(dir string, args ...string) string { //nolint:unparam
		t.Helper()
		cmd := exec.Command(gitPath, args...) //nolint:noctx
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return string(out)
	}

	runGit(repoRoot, "init", "-b", "main")
	runGit(repoRoot, "config", "user.name", "Steiner Test")
	runGit(repoRoot, "config", "user.email", "steiner@example.com")
	if err := os.WriteFile(filepath.Join(repoRoot, "README.md"), []byte("base\n"), 0o644); err != nil {
		t.Fatalf("write initial file: %v", err)
	}
	runGit(repoRoot, "add", "README.md")
	runGit(repoRoot, "commit", "-m", "initial commit")

	worktreeDir := filepath.Join(repoRoot, ".git-worktrees", "step-1a")
	if err := os.MkdirAll(filepath.Dir(worktreeDir), 0o755); err != nil {
		t.Fatalf("mkdir worktree parent: %v", err)
	}
	runGit(repoRoot, "worktree", "add", "-b", "step-1a", worktreeDir, "main")

	if err := os.WriteFile(filepath.Join(worktreeDir, "worktree.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatalf("write worktree file: %v", err)
	}

	cfg := config.SandboxConfig{Enabled: true}
	s := New(cfg, config.PermissionsConfig{}, repoRoot, worktreeDir, t.TempDir(), t.TempDir())
	if err := s.EnsureHome(); err != nil {
		t.Fatalf("ensure sandbox home: %v", err)
	}

	statusCmd := exec.CommandContext(context.Background(), gitPath, "status", "--short")
	statusCmd.Dir = worktreeDir
	statusWrapped, err := s.WrapCommand(statusCmd)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}
	if statusWrapped.Path != bwrapPath {
		t.Fatalf("wrapped status path = %q, want %q", statusWrapped.Path, bwrapPath)
	}
	statusOut, err := statusWrapped.CombinedOutput()
	if err != nil {
		t.Fatalf("git status failed: %v\n%s", err, statusOut)
	}
	if got := strings.TrimSpace(string(statusOut)); got != "?? worktree.txt" {
		t.Fatalf("git status output = %q, want untracked worktree file", got)
	}

	runWrappedGit := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(context.Background(), gitPath, args...)
		cmd.Dir = worktreeDir
		wrapped, err := s.WrapCommand(cmd)
		if err != nil {
			t.Fatalf("wrap command: %v", err)
		}
		out, err := wrapped.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	runWrappedGit("add", "worktree.txt")
	runWrappedGit("commit", "-m", "sandbox commit")
	runWrappedGit("status", "--short")
}

func TestWrapCommand_SSHOverlayIntegration_BwrapSSHConfig(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap/OpenSSH overlay integration only runs on Linux")
	}

	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not installed")
	}
	if err := PrereqCheck(); err != nil {
		t.Skipf("bwrap unusable in this environment: %v", err)
	}
	sshPath, err := exec.LookPath("ssh")
	if err != nil {
		t.Skip("OpenSSH ssh not installed")
	}

	rootFile, err := os.CreateTemp(t.TempDir(), "ssh-overlay-root-*")
	if err != nil {
		t.Fatalf("create root overlay file: %v", err)
	}
	includeFile, err := os.CreateTemp(t.TempDir(), "ssh-overlay-include-*")
	if err != nil {
		t.Fatalf("create include overlay file: %v", err)
	}
	defer func() {
		_ = rootFile.Close()
		_ = includeFile.Close()
	}()
	if _, err := rootFile.WriteString("Include /etc/ssh/ssh_config.d/*.conf\nHost *\n  User overlay-test-user\n"); err != nil {
		t.Fatalf("write root overlay file: %v", err)
	}
	if _, err := includeFile.WriteString("Host *\n  Compression yes\n"); err != nil {
		t.Fatalf("write include overlay file: %v", err)
	}
	if _, err := rootFile.Seek(0, 0); err != nil {
		t.Fatalf("rewind root overlay file: %v", err)
	}
	if _, err := includeFile.Seek(0, 0); err != nil {
		t.Fatalf("rewind include overlay file: %v", err)
	}

	restore := stubSandboxHooks(t, func(string) (string, error) {
		return bwrapPath, nil
	}, func(string, int) (*sshOverlay, error) {
		return &sshOverlay{
			bwrapArgs: []string{
				"--tmpfs", "/etc/ssh/ssh_config.d",
				"--ro-bind-data", "3", "/etc/ssh/ssh_config",
				"--ro-bind-data", "4", "/etc/ssh/ssh_config.d/10-main.conf",
			},
			memfds: []*os.File{rootFile, includeFile},
		}, nil
	})
	defer restore()

	cfg := config.SandboxConfig{Enabled: true}
	rootDir := t.TempDir()
	s := New(cfg, config.PermissionsConfig{}, rootDir, rootDir, t.TempDir(), t.TempDir())
	if err := s.EnsureHome(); err != nil {
		t.Fatalf("ensure sandbox home: %v", err)
	}

	ctx := context.Background()
	original := exec.CommandContext(ctx, sshPath, "-G", "github.com")
	var stdout, stderr bytes.Buffer
	original.Stdout = &stdout
	original.Stderr = &stderr

	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}
	if wrapped == original {
		t.Fatal("expected wrapped command when sandbox enabled and bwrap present")
	}

	if err := wrapped.Run(); err != nil {
		t.Fatalf("wrapped ssh -G failed: %v\nstderr: %s", err, stderr.String())
	}

	if strings.Contains(stderr.String(), "Bad owner or permissions") {
		t.Fatalf("stderr = %q, want no OpenSSH ownership rejection", stderr.String())
	}
	if !strings.Contains(stdout.String(), "user overlay-test-user") {
		t.Fatalf("stdout = %q, want overlay user from synthetic SSH config", stdout.String())
	}
	if !strings.Contains(stdout.String(), "compression yes") {
		t.Fatalf("stdout = %q, want overlay include from synthetic SSH config", stdout.String())
	}
}

// TestWrapCommand_DockerDenied_SandboxStartsSuccessfully guards against the
// bwrap-startup-abort failure mode: an arg list that looks correct in
// isolation but references a bind destination bwrap can't create, aborting
// every sandboxed tool invocation. Asserting only on BuildArgs' return value
// (as the rejected tmp/step-10 prior art did) would not catch this — it
// requires running real bwrap.
func TestWrapCommand_DockerDenied_SandboxStartsSuccessfully(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("bwrap integration only runs on Linux")
	}
	bwrapPath, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap not installed")
	}
	if err := PrereqCheck(); err != nil {
		t.Skipf("bwrap unusable in this environment: %v", err)
	}

	root := t.TempDir()
	cfg := config.SandboxConfig{Enabled: true}
	s := New(cfg, config.PermissionsConfig{Docker: false}, root, root, t.TempDir(), t.TempDir())
	if err := s.EnsureHome(); err != nil {
		t.Fatalf("ensure sandbox home: %v", err)
	}

	original := exec.CommandContext(context.Background(), "true")
	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("wrap command: %v", err)
	}
	if wrapped.Path != bwrapPath {
		t.Fatalf("wrapped path = %q, want %q", wrapped.Path, bwrapPath)
	}

	out, err := wrapped.CombinedOutput()
	if err != nil {
		t.Fatalf("sandboxed command with docker denied failed to start: %v\n%s", err, out)
	}
}

func TestCleanup(t *testing.T) {
	tmpDir := t.TempDir()
	file := filepath.Join(tmpDir, "test.txt")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	s := &Sandbox{tmpDir: tmpDir}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if _, err := os.Stat(tmpDir); !os.IsNotExist(err) {
		t.Fatalf("expected tmpDir to be removed, stat: %v", err)
	}
}

func TestCleanup_EmptyTmpDir(t *testing.T) {
	s := &Sandbox{tmpDir: ""}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
}

func TestResetTmp(t *testing.T) {
	tmpDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmpDir, "a.txt"), []byte("a"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	subDir := filepath.Join(tmpDir, "sub")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := os.WriteFile(filepath.Join(subDir, "b.txt"), []byte("b"), 0o644); err != nil {
		t.Fatalf("write b.txt: %v", err)
	}
	s := &Sandbox{tmpDir: tmpDir}
	if err := s.ResetTmp(); err != nil {
		t.Fatalf("ResetTmp: %v", err)
	}
	if _, err := os.Stat(tmpDir); os.IsNotExist(err) {
		t.Fatal("expected tmpDir to still exist")
	}
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected empty tmpDir, got %d entries", len(entries))
	}
}

func TestResetTmp_EmptyTmpDir(t *testing.T) {
	s := &Sandbox{tmpDir: ""}
	if err := s.ResetTmp(); err != nil {
		t.Fatalf("ResetTmp: %v", err)
	}
}

func stubSandboxHooks(t *testing.T, lookPath func(string) (string, error), prepare func(string, int) (*sshOverlay, error)) func() {
	t.Helper()

	prevLookup := lookupBwrap
	prevPrepare := prepareSSHOverlay
	lookupBwrap = lookPath
	prepareSSHOverlay = prepare

	return func() {
		lookupBwrap = prevLookup
		prepareSSHOverlay = prevPrepare
	}
}

func TestWrapCommandMode_FailsClosedWhenBwrapUnresolvable(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "", exec.ErrNotFound
	}, func(string, int) (*sshOverlay, error) {
		t.Error("ssh overlay must not be prepared when bwrap is unavailable")
		return nil, nil
	})
	defer restore()

	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, "/tmp/workspace", "/tmp/workspace", "/home/user", "/tmp/sandbox-tmp")

	for _, readOnly := range []bool{false, true} {
		original := exec.CommandContext(context.Background(), "echo", "hello")
		wrapped, err := s.WrapCommandMode(original, readOnly)
		if err == nil {
			t.Fatalf("readOnly=%v: expected error when bwrap is unresolvable", readOnly)
		}
		if wrapped != nil {
			t.Errorf("readOnly=%v: expected nil command alongside error, got %v", readOnly, wrapped)
		}
		if !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("readOnly=%v: error %v does not wrap lookup failure", readOnly, err)
		}
	}
}

func TestWrapCommandMode_LookupFailingAfterConstructionNeverUnwrapped(t *testing.T) {
	bwrapPath := filepath.Join(t.TempDir(), "bwrap")
	calls := 0
	restore := stubSandboxHooks(t, func(string) (string, error) {
		calls++
		if calls > 1 {
			return "", exec.ErrNotFound
		}
		return bwrapPath, nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir())

	original := exec.CommandContext(context.Background(), "echo", "hello")
	wrapped, err := s.WrapCommand(original)
	if err != nil {
		t.Fatalf("WrapCommand: %v", err)
	}
	if wrapped == original {
		t.Fatal("command returned unwrapped after later lookup failure")
	}
	if wrapped.Path != bwrapPath {
		t.Errorf("Path = %q, want resolved %q", wrapped.Path, bwrapPath)
	}
	if calls != 1 {
		t.Errorf("bwrap lookup calls = %d, want 1 (resolved once at construction)", calls)
	}
}

func TestNew_ResolvesBwrapToAbsolutePath(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "relative/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, "/tmp/workspace", "/tmp/workspace", "/home/user", t.TempDir())
	wrapped, err := s.WrapCommand(exec.CommandContext(context.Background(), "echo", "hi"))
	if err != nil {
		t.Fatalf("WrapCommand: %v", err)
	}
	if !filepath.IsAbs(wrapped.Path) {
		t.Errorf("Path = %q, want absolute", wrapped.Path)
	}
}

func TestNew_DisabledSkipsBwrapLookup(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		t.Error("lookup must not run when sandbox is disabled")
		return "", exec.ErrNotFound
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	s := New(config.SandboxConfig{}, config.PermissionsConfig{}, "/w", "/w", "/h", "/t")
	original := exec.CommandContext(context.Background(), "echo")
	got, err := s.WrapCommand(original)
	if err != nil || got != original {
		t.Errorf("disabled sandbox: got (%v, %v), want original and nil error", got, err)
	}
}

func TestWrapCommandMode_CreatesPrivateCacheDir(t *testing.T) {
	restore := stubSandboxHooks(t, func(string) (string, error) {
		return "/usr/bin/bwrap", nil
	}, func(string, int) (*sshOverlay, error) {
		return nil, nil
	})
	defer restore()

	for _, tc := range []struct {
		name      string
		bindHost  bool
		wantCache bool
	}{
		{"default", false, true},
		{"bind host cache", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := t.TempDir()
			if err := os.Mkdir(filepath.Join(home, ".cache"), 0o755); err != nil {
				t.Fatalf("mkdir host cache: %v", err)
			}
			s := New(config.SandboxConfig{Enabled: true, BindHostCache: tc.bindHost}, config.PermissionsConfig{}, root, root, home, t.TempDir())
			if _, err := s.WrapCommand(exec.CommandContext(context.Background(), "echo")); err != nil {
				t.Fatalf("WrapCommand: %v", err)
			}
			_, statErr := os.Stat(privateCacheDir(filepath.Join(root, ".steiner", "home")))
			if got := statErr == nil; got != tc.wantCache {
				t.Errorf("private cache dir exists = %v, want %v", got, tc.wantCache)
			}
		})
	}
}
