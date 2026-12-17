package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/delegation"
	"github.com/luispabon/steiner/internal/history"
	"github.com/luispabon/steiner/internal/lsp"
	"github.com/luispabon/steiner/internal/mcp"
	"github.com/luispabon/steiner/internal/prompt"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/quota"
	"github.com/luispabon/steiner/internal/sandbox"
	"github.com/luispabon/steiner/internal/session"
	"github.com/luispabon/steiner/internal/skill"
	"github.com/luispabon/steiner/internal/tool"
	"github.com/luispabon/steiner/internal/tool/builtin"
	"github.com/luispabon/steiner/skills"
)

// newClaudeSubscriptionPool builds the claude_subscription pool. Tests replace
// it to inspect the options passed to the pool.
var newClaudeSubscriptionPool = provider.NewClaudeSubscriptionPool

// warmModelsDevIndex starts the background models.dev load that primes the
// usage pricer's index and returns the signal that closes once the load has
// finished. Runtime-building tests replace it so constructing a runtime never
// reaches the network.
var warmModelsDevIndex = func(resolver *provider.Resolver, ctx context.Context) <-chan struct{} {
	return resolver.WarmModelsDev(ctx)
}

// buildRuntimeQuotaService returns the process quota service. Snapshots persist
// to the default store path. When that path cannot be resolved, the failure is
// logged and the service keeps snapshots in memory only.
func buildRuntimeQuotaService() *quota.Service {
	opts := quota.ServiceOptions{
		Logf: func(format string, args ...any) {
			slog.Warn(fmt.Sprintf(format, args...))
		},
	}
	path, err := quota.DefaultStorePath()
	if err != nil {
		slog.Warn("quota history not persisted", "error", err)
	} else {
		opts.Store = quota.NewStore(path)
	}
	return quota.NewService(opts)
}

// runtimeHTTPClient returns the process-wide HTTP client shared by providers,
// sub-agents, the advisor, model catalog and metadata lookups, resolver probes
// and quota fetchers.
//
// There is no client-level timeout: without a provider timeout, streams can run
// indefinitely. ResponseHeaderTimeout is a 30s safety net for the header phase
// so a stuck server cannot hang the initial read. Providers that set
// config.timeout get Client.Timeout applied in NewOpenAICompat, which reuses one
// transport derived from this base per process: cloned once with
// ResponseHeaderTimeout cleared, so every provider shares this connection pool
// while the user-supplied timeout bounds the whole request (headers + body +
// streaming response).
//
// Connections are pooled per host with no cap on concurrent connections per
// host, so HTTP/1.1-only upstreams serve parallel sub-agent and quota requests
// instead of queueing them behind one streaming response. MaxIdleConns is a
// global budget so switching hosts keeps idle connections warm.
// ProxyFromEnvironment honours HTTP_PROXY/HTTPS_PROXY/NO_PROXY, and the dial and
// handshake timeouts bound stalled connections.
//
// ForceAttemptHTTP2 must stay true: a non-zero DialContext disables HTTP/2
// otherwise. Clone() does not copy the TLSNextProto map that the original's
// lazy setup creates, so a clone with ForceAttemptHTTP2=false would
// conservatively disable HTTP/2 while TLS still advertises "h2". The result is
// "net/http: HTTP/1.x transport connection broken: malformed HTTP response"
// when the upstream negotiates h2.
func runtimeHTTPClient() *http.Client {
	return &http.Client{
		Timeout: 0,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
		},
	}
}

func buildRuntimeRegistry(cfg config.Config, sb *sandbox.Sandbox, workDir string, sup *delegation.Supervisor, envOptions []func(*builtin.Env)) (string, *tool.Registry) {
	registry := runtimeRegistryWithSinkAndMode(cfg, workDir, nil, false, nil, sb, nil, nil, appendEnvOptions(envOptions, withPendingSubAgents(sup))...)
	return workDir, registry
}

// buildRuntimeRegistryWithSandbox rebuilds the registry for a known workDir with a sandbox, MCP and LSP tools.
func buildRuntimeRegistryWithSandbox(cfg config.Config, workDir string, sb *sandbox.Sandbox, mcpMgr *mcp.Manager, lspMgr *lsp.Manager, sup *delegation.Supervisor, envOptions []func(*builtin.Env)) *tool.Registry {
	registry := runtimeRegistryWithSinkAndMode(cfg, workDir, nil, false, nil, sb, mcpMgr, lspMgr, appendEnvOptions(envOptions, withPendingSubAgents(sup))...)
	return registry
}

func discoverRuntimeSkills(ctx context.Context, projectRoot string) (string, fs.FS, []string, map[string]string, map[string]string, error) {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = ""
	}
	roots := prompt.SkillRoots(homeDir, projectRoot)
	loadedSkills, err := skill.Loader{RootDirs: roots, BundledFS: skills.FS}.Discover(ctx)
	if err != nil {
		return "", nil, nil, nil, nil, err
	}
	skillNames := make([]string, 0, len(loadedSkills))
	skillSources := make(map[string]string, len(loadedSkills))
	skillDescriptions := make(map[string]string, len(loadedSkills))
	for _, loaded := range loadedSkills {
		skillNames = append(skillNames, loaded.Name)
		skillSources[loaded.Name] = loaded.Source
		skillDescriptions[loaded.Name] = loaded.Summary
	}
	return homeDir, skills.FS, skillNames, skillSources, skillDescriptions, nil
}

func buildRuntimeSessionStores(homeDir string) (*history.Writer, *session.Store, error) {
	historyWriter, err := history.NewWriter(filepath.Join(homeDir, ".config", "steiner", "history.log"))
	if err != nil {
		return nil, nil, err
	}
	sessionStore, err := session.NewStore(session.DefaultStorePath(homeDir))
	if err != nil {
		return nil, nil, err
	}
	return historyWriter, sessionStore, nil
}

func buildRuntimeInputs(stdin io.Reader) (*bufio.Reader, *bufio.Reader, func() error) {
	sharedInput := bufio.NewReader(stdin)
	approvalInput, approvalClose := openApprovalInput(stdin)
	return sharedInput, approvalInput, approvalClose
}
