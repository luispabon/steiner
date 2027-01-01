//go:build !linux

package sandbox

// retireLegacyHomeCache is a no-op outside Linux. The private cache is never
// retired there: the tmp dir liveness probe that guards the rename and the
// rooted removal are Linux-only. Follow-up: Windows has no startup cleanup for
// .steiner/home/cache, so its users delete the directory manually, as
// documented in docs/user/sandboxing.md.
func retireLegacyHomeCache(LegacyCacheCleanupOptions) <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}
