//go:build !windows

package sandbox

import "errors"

// errMXCUnsupported reports an MXC operation attempted outside Windows.
var errMXCUnsupported = errors.New("MXC sandboxing is only supported on Windows")

// mxcPlatformDeps is the non-Windows selection: every operation that could
// launch or seal a policy is unsupported, so an attached runtime fails closed
// instead of being routed to the Linux backend or running unsandboxed. The pure
// grant helpers stay real so the canonical validator still runs.
func mxcPlatformDeps() mxcWrapDeps {
	return mxcWrapDeps{
		Resolve:         mxcUnsupportedResolve,
		Seal:            mxcUnsupportedSeal,
		SystemEnv:       mxcUnsupportedSystemEnv,
		PlanDirs:        planModeWritableBinds,
		GitWritable:     gitWritableBinds,
		ScopeCommonDirs: mxcScopeCommonDirs,
		HostCacheDirs:   mxcHostCacheDirs,
	}
}

func mxcUnsupportedResolve(string) (string, error) { return "", errMXCUnsupported }

func mxcUnsupportedSeal(string, []byte) (string, string, func() error, error) {
	return "", "", nil, errMXCUnsupported
}

func mxcUnsupportedSystemEnv() ([]string, error) { return nil, errMXCUnsupported }
