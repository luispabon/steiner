package builtin

import (
	"io"
	"os"
	"testing"
)

func copyExecutable(t *testing.T, source, destination string) {
	t.Helper()

	in, err := os.Open(source)
	if err != nil {
		t.Fatalf("open source executable: %v", err)
	}
	defer func() { _ = in.Close() }()

	out, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatalf("create copied executable: %v", err)
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		t.Fatalf("copy executable: %v", err)
	}
	if err := out.Close(); err != nil {
		t.Fatalf("close copied executable: %v", err)
	}
}
