//go:build windows

package sandbox

// mxcPlatformDeps is the Windows selection of the wrapper operations: the
// canonical final-path resolver, the merged sealed-policy writer, the fixed
// system environment and the real Git/cache grant inputs.
func mxcPlatformDeps() mxcWrapDeps {
	return mxcWrapDeps{
		Resolve:         resolveMXCWindowsPath,
		Seal:            sealMXCPolicy,
		SystemEnv:       mxcSystemEnv,
		PlanDirs:        planModeWritableBinds,
		GitWritable:     gitWritableBinds,
		ScopeCommonDirs: mxcScopeCommonDirs,
		HostCacheDirs:   mxcHostCacheDirs,
	}
}
