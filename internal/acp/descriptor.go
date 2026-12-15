package acp

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	sdk "github.com/caelis-labs/acp-go-sdk"

	"github.com/luispabon/steiner/internal/config"
	"github.com/luispabon/steiner/internal/sandbox"
)

// errInvalidSessionInput marks errors caused by invalid caller-supplied session
// input. Handlers map it to an ACP invalid-params error; any other descriptor
// error is an internal failure.
var errInvalidSessionInput = errors.New("invalid session input")

type invalidSessionInputError struct {
	err error
}

func (e *invalidSessionInputError) Error() string { return e.err.Error() }

func (e *invalidSessionInputError) Unwrap() error { return e.err }

func (e *invalidSessionInputError) Is(target error) bool {
	return target == errInvalidSessionInput
}

func invalidSessionInput(err error) error {
	if err == nil {
		return nil
	}
	return &invalidSessionInputError{err: err}
}

func isInvalidSessionInput(err error) bool {
	return errors.Is(err, errInvalidSessionInput)
}

// acpSession is the lazy descriptor and later live handle for one ACP session.
// Construction performs no host initialization. The immutable fields are set
// once before insertion into a sessionRegistry; mu protects the mutable title,
// host, and resume ID. No call that can block runs while mu is held.
type acpSession struct {
	id          string
	cwd         string
	extraRoots  []string
	mcpServers  map[string]config.MCPServerConfig
	preConfig   config.Config
	configTrust config.ProjectTrust

	mu       sync.Mutex
	title    string
	host     SessionHost
	resumeID string
}

// newSessionID creates a random 16-byte hex session ID, matching interactive
// session IDs. Callers generate the ID separately so restored sessions can use
// the same descriptor constructor with their persisted ID.
func newSessionID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate session id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// newSessionDescriptor builds a validated, lazy session descriptor. Inputs are
// validated before any config I/O. The project trust decision is resolved from
// config.InspectProject anchored to the requested cwd: an existing project
// config is loaded only when stored trust or opts.TrustProcessWide permits it,
// otherwise the project layer is skipped with ProjectTrustIgnore; with no
// project config the normal untrusted load applies so an explicit --config path
// still requires trust. Extra roots are canonicalized and validated against the
// loaded config's blocked paths and sandbox guards without starting a sandbox
// or session host.
func newSessionDescriptor(opts ServerOptions, id, cwd string, extras []string, mcp []sdk.McpServer) (*acpSession, error) {
	if strings.TrimSpace(id) == "" {
		return nil, invalidSessionInput(errors.New("session id is required"))
	}
	canonicalCwd, err := canonicalSessionCwd(cwd)
	if err != nil {
		return nil, invalidSessionInput(err)
	}
	mcpServers, err := convertMCPServers(mcp)
	if err != nil {
		return nil, invalidSessionInput(err)
	}
	canonicalExtras, err := canonicalExtraRoots(extras)
	if err != nil {
		return nil, invalidSessionInput(err)
	}
	if opts.LoadConfig == nil {
		return nil, errors.New("acp: config loader is not configured")
	}

	inspection, err := config.InspectProject(config.LoadOptions{WorkingDir: canonicalCwd})
	if err != nil {
		return nil, fmt.Errorf("inspect project config: %w", err)
	}
	trust := sessionConfigTrust(inspection, opts.TrustProcessWide)
	cfg, err := opts.LoadConfig(canonicalCwd, trust)
	if err != nil {
		return nil, fmt.Errorf("load session config: %w", err)
	}
	if err := validateExtraRoots(cfg, canonicalCwd, canonicalExtras); err != nil {
		return nil, invalidSessionInput(err)
	}

	return &acpSession{
		id:          id,
		cwd:         canonicalCwd,
		extraRoots:  canonicalExtras,
		mcpServers:  mcpServers,
		preConfig:   cfg,
		configTrust: trust,
	}, nil
}

func sessionConfigTrust(inspection config.ProjectInspection, processWide bool) config.ProjectTrust {
	switch {
	case processWide || inspection.Trusted:
		return config.ProjectTrustTrusted
	case inspection.ConfigPath != "":
		return config.ProjectTrustIgnore
	default:
		return config.ProjectTrustUntrusted
	}
}

func canonicalSessionCwd(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errors.New("cwd is required")
	}
	if !filepath.IsAbs(raw) {
		return "", fmt.Errorf("cwd %q must be an absolute path", raw)
	}
	resolved, err := filepath.EvalSymlinks(filepath.Clean(raw))
	if err != nil {
		return "", fmt.Errorf("resolve cwd %q: %w", raw, err)
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", fmt.Errorf("stat cwd %q: %w", raw, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("cwd %q is not a directory", raw)
	}
	return filepath.Clean(resolved), nil
}

// canonicalExtraRoots validates that every extra root is an absolute existing
// directory, canonicalizes symlinks, deduplicates, and preserves input order.
func canonicalExtraRoots(rawRoots []string) ([]string, error) {
	if len(rawRoots) == 0 {
		return nil, nil
	}
	seen := make(map[string]struct{}, len(rawRoots))
	out := make([]string, 0, len(rawRoots))
	for _, raw := range rawRoots {
		if strings.TrimSpace(raw) == "" {
			return nil, errors.New("extra root path is empty")
		}
		if !filepath.IsAbs(raw) {
			return nil, fmt.Errorf("extra root %q must be an absolute path", raw)
		}
		resolved, err := filepath.EvalSymlinks(filepath.Clean(raw))
		if err != nil {
			return nil, fmt.Errorf("resolve extra root %q: %w", raw, err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return nil, fmt.Errorf("stat extra root %q: %w", raw, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("extra root %q is not a directory", raw)
		}
		canonical := filepath.Clean(resolved)
		if _, ok := seen[canonical]; ok {
			continue
		}
		seen[canonical] = struct{}{}
		out = append(out, canonical)
	}
	return out, nil
}

// validateExtraRoots reuses sandbox extra-root validation without starting a
// sandbox runtime: the checked roots are rejected when they overlap the primary
// root, .steiner state, git metadata, host mounts, /tmp, or configured blocked
// paths, including symlink aliases and blocked paths relative to the primary
// root.
func validateExtraRoots(cfg config.Config, cwd string, extras []string) error {
	if len(extras) == 0 {
		return nil
	}
	sbCfg := cfg.Sandbox
	// New only resolves bwrap when enabled; validation must not look up or start
	// any service.
	sbCfg.Enabled = false
	sb := sandbox.New(sbCfg, cfg.Permissions, cwd, cwd, "", "")
	if err := sb.SetExtraWritableRoots(extras, cfg.Paths.BlockedPaths); err != nil {
		return fmt.Errorf("validate extra roots: %w", err)
	}
	return nil
}

// titleValue returns the current session title.
func (s *acpSession) titleValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.title
}

// setTitle updates the session title.
func (s *acpSession) setTitle(title string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.title = title
}

// sessionHost returns the initialized host, or nil before host creation.
func (s *acpSession) sessionHost() SessionHost {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.host
}

// setHost records the initialized host. Callers hold no registry lock.
func (s *acpSession) setHost(host SessionHost) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.host = host
}

// resumeSessionID returns the optional stored session ID to resume.
func (s *acpSession) resumeSessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resumeID
}

// setResumeSessionID records the stored session ID to resume. Call before the
// descriptor is published to the registry.
func (s *acpSession) setResumeSessionID(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resumeID = id
}
