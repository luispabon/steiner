//go:build !(windows && mxcembed)

package sandbox

// embeddedLauncher reports that this build carries no launcher payload.
//
//nolint:unused // read by launcher resolution and verification
func embeddedLauncher() []byte {
	return nil
}
