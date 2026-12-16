package acp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/provider"
)

type loadConfigCall struct {
	calls int
	root  string
	trust config.ProjectTrust
}

// setTestHost installs host under the session lock, matching production host
// publication.
func setTestHost(s *acpSession, host SessionHost) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.host = host
}

type failingFactory struct {
	t *testing.T
}

func (f failingFactory) Build(context.Context, SessionSpec) (SessionHost, error) {
	f.t.Fatal("descriptor construction unexpectedly built a session host")
	return nil, nil
}

type stubSessionHost struct{}

func (stubSessionHost) Session() *interactive.Session            { return nil }
func (stubSessionHost) ModelChoices() []modelcatalog.ModelChoice { return nil }
func (stubSessionHost) Close(context.Context) error              { return nil }
func (stubSessionHost) ResolveModel(string) (provider.ResolvedModel, error) {
	return provider.ResolvedModel{}, errors.New("not used")
}

func stubConfigLoader(t *testing.T, cfg config.Config, err error, call *loadConfigCall) func(string, config.ProjectTrust) (config.Config, error) {
	t.Helper()
	return func(root string, trust config.ProjectTrust) (config.Config, error) {
		if call != nil {
			call.calls++
			call.root = root
			call.trust = trust
		}
		if err != nil {
			return config.Config{}, err
		}
		return cfg, nil
	}
}

func isolateHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func mustMkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	return path
}

func mustWriteFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(1314)) {
			t.Skipf("symlinks need developer mode or elevation on windows: %v", err)
		}
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

func mustEvalSymlinks(t *testing.T, path string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatalf("eval symlinks %s: %v", path, err)
	}
	return resolved
}

func TestNewSessionDescriptorConvertsAndCanonicalizes(t *testing.T) {
	isolateHome(t)
	base := t.TempDir()
	root := mustMkdir(t, filepath.Join(base, "project"))
	rootAlias := filepath.Join(base, "project-link")
	mustSymlink(t, root, rootAlias)
	extraA := mustMkdir(t, filepath.Join(base, "extra-a"))
	extraB := mustMkdir(t, filepath.Join(base, "extra-b"))
	extraAlias := filepath.Join(base, "extra-a-link")
	mustSymlink(t, extraA, extraAlias)

	wantConfig := config.Config{
		Paths: config.PathsConfig{
			BlockedPaths: []string{filepath.Join(base, "blocked")},
		},
	}
	var call loadConfigCall
	opts := ServerOptions{
		Factory:    failingFactory{t: t},
		LoadConfig: stubConfigLoader(t, wantConfig, nil, &call),
	}
	mcp := []sdk.McpServer{
		{Stdio: &sdk.McpServerStdio{
			Name:    "local",
			Command: "mcp-server",
			Args:    []string{"--flag"},
			Env:     []sdk.EnvVariable{{Name: "TOKEN", Value: "env-secret"}},
		}},
		{Http: &sdk.McpServerHttpInline{
			Name:    "remote",
			Url:     "https://mcp.example.test/v1",
			Headers: []sdk.HttpHeader{{Name: "Authorization", Value: "Bearer header-secret"}},
		}},
	}

	desc, err := newSessionDescriptor(opts, "session-id", rootAlias, []string{extraB, extraAlias, extraA, extraB}, mcp)
	if err != nil {
		t.Fatalf("newSessionDescriptor() error = %v", err)
	}
	canonicalRoot := mustEvalSymlinks(t, root)
	if desc.id != "session-id" {
		t.Errorf("id = %q, want %q", desc.id, "session-id")
	}
	if desc.cwd != canonicalRoot {
		t.Errorf("cwd = %q, want canonical %q", desc.cwd, canonicalRoot)
	}
	wantExtras := []string{mustEvalSymlinks(t, extraB), mustEvalSymlinks(t, extraA)}
	if !slices.Equal(desc.extraRoots, wantExtras) {
		t.Errorf("extraRoots = %v, want %v", desc.extraRoots, wantExtras)
	}
	wantMCP := map[string]config.MCPServerConfig{
		"local": {
			Enabled:   true,
			Transport: "stdio",
			Command:   "mcp-server",
			Args:      []string{"--flag"},
			Env:       map[string]string{"TOKEN": "env-secret"},
		},
		"remote": {
			Enabled:   true,
			Transport: "http",
			URL:       "https://mcp.example.test/v1",
			Headers:   map[string]string{"Authorization": "Bearer header-secret"},
		},
	}
	if !reflect.DeepEqual(desc.mcpServers, wantMCP) {
		t.Errorf("mcpServers = %#v, want %#v", desc.mcpServers, wantMCP)
	}
	if !reflect.DeepEqual(desc.preConfig, wantConfig) {
		t.Errorf("preConfig = %#v, want %#v", desc.preConfig, wantConfig)
	}
	if desc.configTrust != config.ProjectTrustUntrusted {
		t.Errorf("configTrust = %v, want untrusted", desc.configTrust)
	}
	if desc.titleValue() != "" || desc.sessionHost() != nil || desc.resumeSessionID() != "" {
		t.Errorf("mutable state = title %q host %v resume %q, want zero values", desc.titleValue(), desc.sessionHost(), desc.resumeSessionID())
	}
	if call.calls != 1 || call.root != canonicalRoot || call.trust != config.ProjectTrustUntrusted {
		t.Errorf("LoadConfig call = %+v, want one call root %q trust untrusted", call, canonicalRoot)
	}

	desc.setTitle("Restored title")
	desc.setResumeSessionID("session-id")
	if desc.titleValue() != "Restored title" {
		t.Errorf("title = %q, want %q", desc.titleValue(), "Restored title")
	}
	if desc.resumeSessionID() != "session-id" {
		t.Errorf("resumeSessionID = %q, want %q", desc.resumeSessionID(), "session-id")
	}
}

func TestNewSessionDescriptorExplicitConfigPath(t *testing.T) {
	home := isolateHome(t)
	root := mustMkdir(t, filepath.Join(t.TempDir(), "project"))
	configPath := mustWriteFile(t, filepath.Join(t.TempDir(), "custom.yaml"), "sandbox:\n  enabled: true\n")
	var call loadConfigCall
	opts := ServerOptions{ConfigPath: configPath, LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
	if _, err := newSessionDescriptor(opts, "session", root, nil, nil); err != nil {
		t.Fatal(err)
	}
	if call.trust != config.ProjectTrustIgnore {
		t.Errorf("explicit config trust = %v, want ignore until trusted", call.trust)
	}
	inspection, err := config.InspectProject(config.LoadOptions{HomeDir: home, WorkingDir: root, CLI: config.CLIOverrides{ConfigPath: configPath}})
	if err != nil {
		t.Fatal(err)
	}
	if inspection.ConfigPath != configPath {
		t.Errorf("inspected config path = %q, want %q", inspection.ConfigPath, configPath)
	}
	missing := filepath.Join(t.TempDir(), "missing.yaml")
	if _, err := newSessionDescriptor(ServerOptions{ConfigPath: missing, LoadConfig: stubConfigLoader(t, config.Config{}, nil, nil)}, "session", root, nil, nil); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("missing explicit config error = %v, want does not exist", err)
	}
}

func TestNewSessionDescriptorTrustDecision(t *testing.T) {
	tests := []struct {
		name          string
		projectConfig bool
		storedTrust   bool
		processWide   bool
		wantTrust     config.ProjectTrust
	}{
		{name: "no project config", wantTrust: config.ProjectTrustUntrusted},
		{name: "no project config process trusted", processWide: true, wantTrust: config.ProjectTrustTrusted},
		{name: "project config untrusted", projectConfig: true, wantTrust: config.ProjectTrustIgnore},
		{name: "project config stored trusted", projectConfig: true, storedTrust: true, wantTrust: config.ProjectTrustTrusted},
		{name: "project config process trusted", projectConfig: true, processWide: true, wantTrust: config.ProjectTrustTrusted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := isolateHome(t)
			root := mustMkdir(t, filepath.Join(t.TempDir(), "project"))
			if tt.projectConfig {
				mustWriteFile(t, filepath.Join(root, ".steiner", "config.yaml"), "sandbox:\n  enabled: true\n")
			}
			canonicalRoot := mustEvalSymlinks(t, root)
			if tt.storedTrust {
				if err := config.TrustProject(config.LoadOptions{HomeDir: home}, canonicalRoot, time.Now().UTC()); err != nil {
					t.Fatalf("TrustProject: %v", err)
				}
			}
			var call loadConfigCall
			cfg := config.Config{Sandbox: config.SandboxConfig{Enabled: true}}
			opts := ServerOptions{
				LoadConfig:       stubConfigLoader(t, cfg, nil, &call),
				TrustProcessWide: tt.processWide,
			}
			desc, err := newSessionDescriptor(opts, "session-id", root, nil, nil)
			if err != nil {
				t.Fatalf("newSessionDescriptor() error = %v", err)
			}
			if call.calls != 1 {
				t.Errorf("LoadConfig calls = %d, want 1", call.calls)
			}
			if call.root != canonicalRoot {
				t.Errorf("LoadConfig root = %q, want %q", call.root, canonicalRoot)
			}
			if call.trust != tt.wantTrust {
				t.Errorf("LoadConfig trust = %v, want %v", call.trust, tt.wantTrust)
			}
			if desc.configTrust != tt.wantTrust {
				t.Errorf("configTrust = %v, want %v", desc.configTrust, tt.wantTrust)
			}
		})
	}
}

func TestNewSessionDescriptorRejectsInvalidInput(t *testing.T) {
	base := t.TempDir()
	file := mustWriteFile(t, filepath.Join(base, "file"), "x")
	validRoot := mustMkdir(t, filepath.Join(base, "project"))

	cwdTests := []struct {
		name string
		cwd  string
	}{
		{name: "empty", cwd: ""},
		{name: "relative", cwd: "relative/project"},
		{name: "missing", cwd: filepath.Join(base, "missing")},
		{name: "file", cwd: file},
	}
	for _, tt := range cwdTests {
		t.Run("cwd "+tt.name, func(t *testing.T) {
			call := 0
			opts := ServerOptions{LoadConfig: func(string, config.ProjectTrust) (config.Config, error) {
				call++
				return config.Config{}, nil
			}}
			_, err := newSessionDescriptor(opts, "session-id", tt.cwd, nil, nil)
			if err == nil {
				t.Fatal("newSessionDescriptor() error = nil, want invalid input")
			}
			if !isInvalidSessionInput(err) {
				t.Errorf("error %v does not match the invalid-input category", err)
			}
			if call != 0 {
				t.Errorf("LoadConfig calls = %d, want 0 after invalid cwd", call)
			}
		})
	}

	t.Run("empty id", func(t *testing.T) {
		call := 0
		opts := ServerOptions{LoadConfig: func(string, config.ProjectTrust) (config.Config, error) {
			call++
			return config.Config{}, nil
		}}
		_, err := newSessionDescriptor(opts, "   ", validRoot, nil, nil)
		if err == nil || !isInvalidSessionInput(err) {
			t.Fatalf("newSessionDescriptor(empty id) = %v, want invalid input", err)
		}
		if call != 0 {
			t.Errorf("LoadConfig calls = %d, want 0 after invalid id", call)
		}
	})
}

func TestNewSessionDescriptorInvalidMCPNoSecretLeak(t *testing.T) {
	const (
		envSecret    = "ENV_SECRET_VALUE_123"
		headerSecret = "HEADER_SECRET_VALUE_456"
		urlSecret    = "URL_SECRET_789"
	)
	isolateHome(t)
	root := mustMkdir(t, filepath.Join(t.TempDir(), "project"))
	tests := []struct {
		name    string
		servers []sdk.McpServer
		secrets []string
	}{
		{
			name: "stdio duplicate env",
			servers: []sdk.McpServer{{Stdio: &sdk.McpServerStdio{
				Name:    "local",
				Command: "mcp",
				Env: []sdk.EnvVariable{
					{Name: "TOKEN", Value: envSecret},
					{Name: "TOKEN", Value: "other-secret"},
				},
			}}},
			secrets: []string{envSecret, "other-secret"},
		},
		{
			name: "http invalid header value",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name:    "remote",
				Url:     "https://mcp.example.test/v1",
				Headers: []sdk.HttpHeader{{Name: "Authorization", Value: "Bearer " + headerSecret + "\r\nX: y"}},
			}}},
			secrets: []string{headerSecret},
		},
		{
			name: "http invalid url",
			servers: []sdk.McpServer{{Http: &sdk.McpServerHttpInline{
				Name: "remote",
				Url:  "ftp://user:" + urlSecret + "@example.test/mcp",
			}}},
			secrets: []string{urlSecret},
		},
		{
			name:    "sse",
			servers: []sdk.McpServer{{Sse: &sdk.McpServerSseInline{Name: "legacy", Url: "https://example.test/sse"}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			call := 0
			opts := ServerOptions{LoadConfig: func(string, config.ProjectTrust) (config.Config, error) {
				call++
				return config.Config{}, nil
			}}
			_, err := newSessionDescriptor(opts, "session-id", root, nil, tt.servers)
			if err == nil {
				t.Fatal("newSessionDescriptor() error = nil, want invalid input")
			}
			if !isInvalidSessionInput(err) {
				t.Errorf("error %v does not match the invalid-input category", err)
			}
			if call != 0 {
				t.Errorf("LoadConfig calls = %d, want 0 after invalid MCP", call)
			}
			for _, secret := range tt.secrets {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error %q leaks secret %q", err.Error(), secret)
				}
			}
		})
	}
}

func TestNewSessionDescriptorExtraRoots(t *testing.T) {
	base := t.TempDir()
	project := mustMkdir(t, filepath.Join(base, "project"))
	inside := mustMkdir(t, filepath.Join(project, "sub"))
	steinerDir := mustMkdir(t, filepath.Join(project, ".steiner"))
	blocked := mustMkdir(t, filepath.Join(base, "blocked"))
	blockedChild := mustMkdir(t, filepath.Join(blocked, "child"))
	blockedAlias := filepath.Join(base, "blocked-link")
	mustSymlink(t, blocked, blockedAlias)
	siblingBlocked := mustMkdir(t, filepath.Join(base, "sibling-blocked"))
	extraFile := mustWriteFile(t, filepath.Join(base, "file"), "x")

	tests := []struct {
		name        string
		extras      []string
		blockedPath []string
		wantLoad    int
	}{
		{name: "empty", extras: []string{""}, wantLoad: 0},
		{name: "relative", extras: []string{"relative/root"}, wantLoad: 0},
		{name: "missing", extras: []string{filepath.Join(base, "missing")}, wantLoad: 0},
		{name: "file", extras: []string{extraFile}, wantLoad: 0},
		{name: "project root", extras: []string{project}, wantLoad: 1},
		{name: "inside project", extras: []string{inside}, wantLoad: 1},
		{name: "steiner state", extras: []string{steinerDir}, wantLoad: 1},
		{name: "contains project", extras: []string{base}, wantLoad: 1},
		{name: "blocked path equal", extras: []string{blocked}, blockedPath: []string{blocked}, wantLoad: 1},
		{name: "blocked path child", extras: []string{blockedChild}, blockedPath: []string{blocked}, wantLoad: 1},
		{name: "blocked path symlink alias", extras: []string{blockedAlias}, blockedPath: []string{blocked}, wantLoad: 1},
		{name: "blocked path configured symlink alias", extras: []string{blocked}, blockedPath: []string{blockedAlias}, wantLoad: 1},
		{name: "relative blocked path", extras: []string{siblingBlocked}, blockedPath: []string{"../sibling-blocked"}, wantLoad: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			isolateHome(t)
			call := 0
			cfg := config.Config{Paths: config.PathsConfig{BlockedPaths: tt.blockedPath}}
			opts := ServerOptions{LoadConfig: func(string, config.ProjectTrust) (config.Config, error) {
				call++
				return cfg, nil
			}}
			_, err := newSessionDescriptor(opts, "session-id", project, tt.extras, nil)
			if err == nil {
				t.Fatal("newSessionDescriptor() error = nil, want invalid extra root")
			}
			if !isInvalidSessionInput(err) {
				t.Errorf("error %v does not match the invalid-input category", err)
			}
			if call != tt.wantLoad {
				t.Errorf("LoadConfig calls = %d, want %d", call, tt.wantLoad)
			}
		})
	}
}

func TestNewSessionDescriptorInternalErrors(t *testing.T) {
	t.Run("missing loader", func(t *testing.T) {
		isolateHome(t)
		root := mustMkdir(t, filepath.Join(t.TempDir(), "project"))
		_, err := newSessionDescriptor(ServerOptions{}, "session-id", root, nil, nil)
		if err == nil {
			t.Fatal("newSessionDescriptor() error = nil, want internal error")
		}
		if isInvalidSessionInput(err) {
			t.Errorf("error %v matched invalid-input category, want internal", err)
		}
	})

	t.Run("config loader error", func(t *testing.T) {
		isolateHome(t)
		root := mustMkdir(t, filepath.Join(t.TempDir(), "project"))
		loaderErr := errors.New("loader failed")
		opts := ServerOptions{LoadConfig: stubConfigLoader(t, config.Config{}, loaderErr, nil)}
		_, err := newSessionDescriptor(opts, "session-id", root, nil, nil)
		if !errors.Is(err, loaderErr) {
			t.Fatalf("newSessionDescriptor() error = %v, want wrapping %v", err, loaderErr)
		}
		if isInvalidSessionInput(err) {
			t.Errorf("error %v matched invalid-input category, want internal", err)
		}
	})

	t.Run("inspect error", func(t *testing.T) {
		base := t.TempDir()
		root := mustMkdir(t, filepath.Join(base, "project"))
		homeFile := mustWriteFile(t, filepath.Join(base, "home-file"), "x")
		t.Setenv("HOME", homeFile)
		var call loadConfigCall
		opts := ServerOptions{LoadConfig: stubConfigLoader(t, config.Config{}, nil, &call)}
		_, err := newSessionDescriptor(opts, "session-id", root, nil, nil)
		if err == nil {
			t.Fatal("newSessionDescriptor() error = nil, want inspect error")
		}
		if isInvalidSessionInput(err) {
			t.Errorf("error %v matched invalid-input category, want internal", err)
		}
		if call.calls != 0 {
			t.Errorf("LoadConfig calls = %d, want 0 after inspect error", call.calls)
		}
	})
}

func TestAcpSessionMutableStateConcurrency(t *testing.T) {
	desc := &acpSession{id: "session-id"}
	host := stubSessionHost{}
	desc.setTitle("initial")
	setTestHost(desc, host)
	desc.setResumeSessionID("resume-id")
	if desc.titleValue() != "initial" {
		t.Errorf("title = %q, want initial", desc.titleValue())
	}
	if got := desc.sessionHost(); got != host {
		t.Errorf("sessionHost = %v, want stored host", got)
	}
	if desc.resumeSessionID() != "resume-id" {
		t.Errorf("resumeSessionID = %q, want resume-id", desc.resumeSessionID())
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				desc.setTitle(fmt.Sprintf("title-%d-%d", i, j))
				_ = desc.titleValue()
				_ = desc.sessionHost()
				_ = desc.resumeSessionID()
			}
		}(i)
	}
	wg.Wait()
}

func TestNewSessionID(t *testing.T) {
	seen := make(map[string]struct{})
	for i := 0; i < 16; i++ {
		id, err := newSessionID()
		if err != nil {
			t.Fatalf("newSessionID() error = %v", err)
		}
		if len(id) != 32 {
			t.Fatalf("newSessionID() length = %d, want 32", len(id))
		}
		for _, c := range id {
			if !strings.ContainsRune("0123456789abcdef", c) {
				t.Fatalf("newSessionID() = %q contains non-hex rune %q", id, c)
			}
		}
		if _, dup := seen[id]; dup {
			t.Fatalf("newSessionID() returned duplicate %q", id)
		}
		seen[id] = struct{}{}
	}
}
