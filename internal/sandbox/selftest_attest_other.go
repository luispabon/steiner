//go:build !windows

package sandbox

import (
	"errors"
	"io"
	"os"
)

// selftestFixturesAttest reports that no non-Windows build has a verified
// handle identity to bind a fixture object to.
func selftestFixturesAttest() bool { return false }

// holdSelftestFixture refuses attestation off Windows: only the Windows backend
// can bind the created object to the handle the self-test deletes through.
func holdSelftestFixture(string, string) (selftestFixtureHold, error) {
	return nil, errors.New("fixture attestation requires the Windows backend")
}

// selftestCreateAttested and selftestAttestObject only keep the non-Windows
// builds compiling: selftestFixturesAttest refuses the attesting invocation
// before either can run.
func selftestCreateAttested(string) (*os.File, error) {
	return nil, errors.New("fixture attestation requires the Windows backend")
}

func selftestAttestObject(io.Writer, string, *os.File) error {
	return errors.New("fixture attestation requires the Windows backend")
}
