package acp

import (
	"context"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/interactive"
	"github.com/luispabon/steiner/internal/modelcatalog"
	"github.com/luispabon/steiner/internal/output"
	"github.com/luispabon/steiner/internal/provider"
	"github.com/luispabon/steiner/internal/tool/builtin"
)

// SessionFactory builds the runtime behind one ACP session.
type SessionFactory interface {
	// Build creates a session host from spec. ctx is the session-owned host
	// lifetime derived from the connection lifetime, not a prompt request
	// context; Build must not retain any request context, and the runtime
	// (including MCP processes) must stop when ctx is canceled.
	Build(ctx context.Context, spec SessionSpec) (SessionHost, error)
}

// SessionSpec is the input to SessionFactory.Build.
type SessionSpec struct {
	ProjectRoot     string
	ExtraRoots      []string
	MCPServers      map[string]config.MCPServerConfig
	ConfigTrust     config.ProjectTrust
	ToolEnvOptions  []func(*builtin.Env)
	Events          output.EventSink
	ThreadID        string
	ResumeSessionID string
}

// SessionHost is the live runtime the ACP server drives for one session.
type SessionHost interface {
	// Session returns the interactive session owned by the host.
	Session() *interactive.Session
	// ModelChoices returns the selectable models for the session.
	ModelChoices() []modelcatalog.ModelChoice
	// ResolveModel resolves a model alias against the session configuration.
	ResolveModel(alias string) (provider.ResolvedModel, error)
	// Close releases the session runtime.
	Close(ctx context.Context) error
}
