package sandbox

import "os"

const sshSystemConfigPath = "/etc/ssh/ssh_config"

// sshOverlay owns the generated bwrap args and any memfd-backed files.
type sshOverlay struct {
	bwrapArgs []string
	memfds    []*os.File
}
