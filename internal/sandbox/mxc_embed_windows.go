//go:build windows && mxcembed

package sandbox

import _ "embed"

//go:embed mxcbin/wxc-exec.exe
var mxcLauncherBytes []byte

// embeddedLauncher returns the pinned launcher payload embedded by the
// mxcembed build tag.
func embeddedLauncher() []byte {
	return mxcLauncherBytes
}
