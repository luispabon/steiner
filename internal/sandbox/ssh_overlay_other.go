//go:build !linux

package sandbox

func (o *sshOverlay) Close() error {
	return nil
}

func prepareSSHOverlayFromPath(_ string, _ int) (*sshOverlay, error) {
	return nil, nil
}
