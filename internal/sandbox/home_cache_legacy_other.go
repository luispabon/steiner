//go:build !linux

package sandbox

// retireLegacyHomeCache is a no-op outside Linux. The private cache is never
// retired there: the tmp dir liveness probe that guards the rename and
// forceRemoveAll that removes the tree are Linux-only.
func retireLegacyHomeCache(LegacyCacheCleanupOptions) <-chan struct{} {
	done := make(chan struct{})
	close(done)
	return done
}
