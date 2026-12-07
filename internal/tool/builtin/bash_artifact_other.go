//go:build !unix && !windows

package builtin

import "errors"

// savePlatform fails explicitly: race-free no-follow directory
// traversal is only implemented for unix and windows.
func (*bashArtifactStore) savePlatform(_ []byte) (string, error) {
	return "", errors.New("bash artifact storage is not supported on this platform")
}
