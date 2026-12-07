//go:build (unix && !aix) || windows

package oauth

// tokenLockSupported reports where internal/filelock provides a real
// cross-process lock: tests that need exclusion skip where Acquire degrades to
// an unsupported lock.
const tokenLockSupported = true
