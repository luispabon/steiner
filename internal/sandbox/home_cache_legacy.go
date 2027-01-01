package sandbox

// legacyCachePrefix names a retired per-project private cache directory. The
// private cache is renamed to one before it is removed, so an interrupted
// removal leaves nothing behind that a sandbox could still bind as its cache.
const legacyCachePrefix = "cache.legacy-"

// LegacyCacheCleanupOptions are the inputs of RetireLegacyHomeCache.
type LegacyCacheCleanupOptions struct {
	// ProjectRoot is the project whose private cache
	// <ProjectRoot>/.steiner/home/cache is retired.
	ProjectRoot string
	// TmpDirParent is the sandbox tmp parent directory. A live session holding
	// a tmp dir lock there keeps the private cache in place, because that
	// session may be binding it.
	TmpDirParent string
	// OwnTmpDir is this session's sandbox tmp dir. It is excluded from the
	// liveness probe, which would otherwise collide with the lock this session
	// holds on it.
	OwnTmpDir string
}

// RetireLegacyHomeCache retires the per-project private sandbox cache that
// sandbox.bind_host_cache no longer uses. It renames
// <ProjectRoot>/.steiner/home/cache to a cache.legacy-<hex> name when that
// directory is a real directory with no symlinked component and no other live
// session holds a sandbox tmp dir lock under TmpDirParent, then removes every
// cache.legacy-* directory under .steiner/home in the background. The returned
// channel is closed when that removal ends; callers do not have to wait for it,
// and an entry that survives is removed by the next startup. Removal errors are
// logged and never returned. It is a no-op outside Linux.
func RetireLegacyHomeCache(opts LegacyCacheCleanupOptions) <-chan struct{} {
	return retireLegacyHomeCache(opts)
}
