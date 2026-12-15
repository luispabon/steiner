package acp

import (
	"context"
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
// host, host lifetime cancel, resume ID, and close reservation. No call that
// can block runs while mu is held.
type acpSession struct {
	id          string
	cwd         string
	extraRoots  []string
	mcpServers  map[string]config.MCPServerConfig
	preConfig   config.Config
	configTrust config.ProjectTrust

	mu           sync.Mutex
	titleMu      sync.Mutex
	title        string
	titleVersion uint64
	host         SessionHost
	hostCancel   context.CancelCauseFunc
	resumeID     string
	closing      *sessionCloseCall
	build        *sessionHostBuild
	trust        config.ProjectTrust
	trustSet     bool
	// proto is the prompt controller and update sink created on demand by the
	// first prompt, then immutable. Guarded by mu for publication against close.
	proto *sessionProtocol
	// configCoord holds the session's config option store and the last option
	// and mode state sent to the client. Guarded by mu for lazy creation.
	configCoord *configOptionCoordinator
	// suppressHostReplay drops the interactive transcript replay emitted when a
	// session/load descriptor's host resumes; session/load already replayed it.
	suppressHostReplay bool
	// commands and publishedSkills are the available commands published after
	// session/new, fixed for the descriptor lifetime before registry insertion.
	commands        []sdk.AvailableCommand
	commandSet      commandSet
	publishedSkills []string
}

// sessionCloseCall is one in-flight close attempt. The first closer owns the
// close; concurrent closers wait for done and read err after it closes.
type sessionCloseCall struct {
	done chan struct{}
	err  error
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
		configCoord: newConfigOptionCoordinator(newConfigOptionStore(cfg)),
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

// setPublishedSkills computes the session's published command list and skill
// name set. Call before publishing the descriptor in the registry; the fields
// are read-only afterwards.
func (s *acpSession) setPublishedSkills(skills []SkillInfo) {
	commands := publishedCommands(skills)
	s.commands = commands
	s.commandSet = newCommandSet(commands)
	names := make([]string, 0, len(commands))
	for _, command := range commands {
		if isBuiltinCommand(command.Name) {
			continue
		}
		names = append(names, command.Name)
	}
	s.publishedSkills = names
}

// availableCommands returns a copy of the session's published commands.
func (s *acpSession) availableCommands() []sdk.AvailableCommand {
	return append([]sdk.AvailableCommand(nil), s.commands...)
}

// publishedSkillNames returns a copy of the session's published skill names.
func (s *acpSession) publishedSkillNames() []string {
	return append([]string(nil), s.publishedSkills...)
}

// parseCommand recognises a prompt command against the session's published
// command set.
func (s *acpSession) parseCommand(blocks []sdk.ContentBlock) (parsedCommand, bool) {
	return parsePromptCommand(blocks, s.commandSet)
}

// titleValue returns the current session title.
func (s *acpSession) titleValue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.title
}

// setTitle updates the session title and bumps its version so a concurrent
// bootstrap title application can detect the newer value.
func (s *acpSession) closingErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing != nil {
		return errSessionClosing
	}
	return nil
}

func (s *acpSession) setTitle(title string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.title = title
	s.titleVersion++
}

// setTitleBeforeHost records title when no host is published yet, or returns
// the published host for the caller to rename outside the descriptor lock. The
// descriptor update and host check share one critical section with bootstrap
// publication, so a pre-bootstrap title set is never lost and a post-publish
// title set renames the live host.
func (s *acpSession) setTitleBeforeHost(title string) (SessionHost, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.host != nil {
		return s.host, true
	}
	s.title = title
	s.titleVersion++
	return nil, false
}

// protocolSnapshot returns the per-session prompt wiring published on demand
// by the first prompt, or nil before it exists.
func (s *acpSession) protocolSnapshot() *sessionProtocol {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.proto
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

// beginClose reserves the descriptor for closing and snapshots its host,
// in-flight build, and published host lifetime cancel. The leader must cancel
// any build, wait for it to retire, close the host, cancel the host lifetime,
// and then finishClose, all outside every lock. A concurrent closer receives
// the same call and waits for done. A successful close leaves the reservation
// in place so a stale handler cannot start a second close after the registry
// detaches the descriptor; a failed close releases it so close can be retried.
func (s *acpSession) beginClose() (SessionHost, *sessionHostBuild, context.CancelCauseFunc, *sessionCloseCall, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing != nil {
		return nil, nil, nil, s.closing, false
	}
	call := &sessionCloseCall{done: make(chan struct{})}
	s.closing = call
	return s.host, s.build, s.hostCancel, call, true
}

// finishClose publishes the result of the leader's close attempt and wakes
// concurrent closers. A failed attempt clears the closing reservation.
func (s *acpSession) finishClose(call *sessionCloseCall, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	call.err = err
	if err != nil && s.closing == call {
		s.closing = nil
	}
	close(call.done)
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
