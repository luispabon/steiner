//go:build !windows

package tool

// expandShortNames returns path unchanged. 8.3 short names exist only on
// Windows volumes.
func expandShortNames(path string) string {
	return path
}

// expandShortNamesErr returns path unchanged and no error. 8.3 short names
// exist only on Windows volumes.
func expandShortNamesErr(path string) (string, error) {
	return path, nil
}
