package sandbox

import (
	"errors"
	"fmt"
)

// ErrSandboxConfigConflict reports a Windows sandbox policy that cannot be
// built from the configured paths, grants or host mounts. Startup validates
// both policy modes before staging, so a malformed or conflicting
// configuration fails closed instead of producing an unusable or over-broad
// policy. The wrapped cause names the setting or path at fault.
var ErrSandboxConfigConflict = errors.New("sandbox configuration conflict")

// ValidateWindowsPolicies builds the read-write and read-only MXC policies the
// session would use and reports the first configuration error. It resolves and
// validates every grant with the canonical Windows resolver, then renders the
// real policy for each mode from the sandbox work directory and policy
// environment. The grants include the paths a wrap prepares before it runs
// (the scoped Git logs directory and the unscoped plan-mode directories), so a
// conflict in a grant that preparation would create cannot be masked by an
// unavailable platform. It never creates, mutates or locks a path, chooses a
// temporary directory, starts a process or attaches the launch runtime, so
// startup can run it before staging. An empty protectedDir or session tmp
// directory is refused; gitRoot may be empty when platform discovery has not
// run yet, so configuration validation still runs first.
func (s *Sandbox) ValidateWindowsPolicies(protectedDir, gitRoot string) error {
	return s.validateWindowsPolicies(protectedDir, gitRoot, s.prospectiveMXCGrants)
}

// validateWindowsPolicies is ValidateWindowsPolicies with an injected grant
// projection, so portable tests exercise the same validation and policy build
// with Windows paths.
func (s *Sandbox) validateWindowsPolicies(protectedDir, gitRoot string, grantsFor func(bool, string, string) (mxcGrants, error)) error {
	if protectedDir == "" {
		return fmt.Errorf("%w: protected directory is empty", ErrSandboxConfigConflict)
	}
	if s.tmpDir == "" {
		return fmt.Errorf("%w: session tmp directory is empty", ErrSandboxConfigConflict)
	}
	env := s.mxcPolicyEnv(nil, nil)
	for _, mode := range []struct {
		name     string
		readOnly bool
	}{
		{name: "readwrite"},
		{name: "readonly", readOnly: true},
	} {
		grants, err := grantsFor(mode.readOnly, protectedDir, gitRoot)
		if err != nil {
			return fmt.Errorf("%w: %s policy grants: %w", ErrSandboxConfigConflict, mode.name, err)
		}
		if _, err := buildMXCPolicy(mxcPolicyInput{
			Cwd:       s.workDir,
			Env:       env,
			ReadWrite: grants.RW,
			ReadOnly:  grants.RO,
		}); err != nil {
			return fmt.Errorf("%w: %s policy: %w", ErrSandboxConfigConflict, mode.name, err)
		}
	}
	return nil
}
