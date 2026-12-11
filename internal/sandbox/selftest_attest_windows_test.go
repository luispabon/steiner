//go:build windows

package sandbox

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// TestSelftestAttestedHold_LiveSharing proves the host can open the fixture
// object for deletion while the fixture's write handle is still open, because
// the fixture shares delete access.
func TestSelftestAttestedHold_LiveSharing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe")
	file, err := selftestCreateAttested(path)
	if err != nil {
		t.Fatalf("selftestCreateAttested() error = %v", err)
	}
	identity, err := mxcSealIdentityOf(windows.Handle(file.Fd()))
	if err != nil {
		t.Fatalf("identify the created fixture object: %v", err)
	}
	hold, err := holdSelftestFixture(path, identity.String())
	if err != nil {
		t.Fatalf("holdSelftestFixture() with the fixture handle open: %v", err)
	}
	if _, err := file.WriteString(selftestFixtureContent); err != nil {
		t.Errorf("write through the fixture handle: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close the fixture handle: %v", err)
	}
	if err := hold.Remove(); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture entry still exists (err %v), want the verified handle to delete it", err)
	}
}

func TestSelftestAttestedHold_IdentityMismatch(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	other := filepath.Join(dir, "other")
	targetFile, err := selftestCreateAttested(target)
	if err != nil {
		t.Fatalf("create target: %v", err)
	}
	if err := targetFile.Close(); err != nil {
		t.Fatalf("close target: %v", err)
	}
	otherFile, err := selftestCreateAttested(other)
	if err != nil {
		t.Fatalf("create other: %v", err)
	}
	identity, err := mxcSealIdentityOf(windows.Handle(otherFile.Fd()))
	if err != nil {
		t.Fatalf("identify other: %v", err)
	}
	if err := otherFile.Close(); err != nil {
		t.Fatalf("close other: %v", err)
	}

	if _, err := holdSelftestFixture(target, identity.String()); err == nil || !strings.Contains(err.Error(), "not the attested") {
		t.Fatalf("holdSelftestFixture(mismatched identity) error = %v, want the identity refusal", err)
	}
	if _, err := os.Lstat(target); err != nil {
		t.Fatalf("mismatched entry was removed: %v", err)
	}
}

func TestSelftestAttestedHold_Replacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "probe")
	file, err := selftestCreateAttested(path)
	if err != nil {
		t.Fatalf("create probe: %v", err)
	}
	identity, err := mxcSealIdentityOf(windows.Handle(file.Fd()))
	if err != nil {
		t.Fatalf("identify probe: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close probe: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove the attested object: %v", err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatalf("stand a replacement in place: %v", err)
	}

	if _, err := holdSelftestFixture(path, identity.String()); err == nil {
		t.Fatal("holdSelftestFixture(replacement) = nil, want a refusal")
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("replacement entry was removed: %v", err)
	}
}

func TestSelftestAttestedHold_MultiplyLinked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "probe")
	file, err := selftestCreateAttested(path)
	if err != nil {
		t.Fatalf("create probe: %v", err)
	}
	identity, err := mxcSealIdentityOf(windows.Handle(file.Fd()))
	if err != nil {
		t.Fatalf("identify probe: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close probe: %v", err)
	}
	if err := os.Link(path, filepath.Join(dir, "second")); err != nil {
		t.Skipf("hard link unsupported here: %v", err)
	}

	if _, err := holdSelftestFixture(path, identity.String()); err == nil || !strings.Contains(err.Error(), "links") {
		t.Fatalf("holdSelftestFixture(multiply linked) error = %v, want the link refusal", err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("multiply-linked entry was removed: %v", err)
	}
}

func TestSelftestAttestedHold_ReparsePoint(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatalf("seed target: %v", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation refused: %v", err)
	}
	attested, err := os.Open(target)
	if err != nil {
		t.Fatalf("open target: %v", err)
	}
	identity, err := mxcSealIdentityOf(windows.Handle(attested.Fd()))
	if err != nil {
		t.Fatalf("identify target: %v", err)
	}
	if err := attested.Close(); err != nil {
		t.Fatalf("close target: %v", err)
	}

	if _, err := holdSelftestFixture(link, identity.String()); err == nil || !strings.Contains(err.Error(), "reparse point") {
		t.Fatalf("holdSelftestFixture(reparse point) error = %v, want the reparse refusal", err)
	}
}

func TestSelftestParseIdentity(t *testing.T) {
	tests := []struct {
		name    string
		text    string
		wantErr string
	}{
		{name: "valid", text: "0badc0de:00000000deadbeef"},
		{name: "uppercase", text: "0BADC0DE:00000000DEADBEEF", wantErr: "not canonical"},
		{name: "no volume", text: "0badc0:00000000deadbeef", wantErr: "not <8 hex>"},
		{name: "no colon", text: "0badc0de00000000deadbeef", wantErr: "not <8 hex>"},
		{name: "zero index", text: "0badc0de:0000000000000000", wantErr: "no object index"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := selftestParseIdentity(tc.text)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("selftestParseIdentity(%q) error = %v, want text %q", tc.text, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("selftestParseIdentity(%q) error = %v", tc.text, err)
			}
			if got.String() != tc.text {
				t.Fatalf("selftestParseIdentity(%q) = %s, want the same identity", tc.text, got)
			}
		})
	}
}

// TestRunSelfTestFixture_AttestedHandshake runs the real fixture end to end:
// it attests on stderr, the host opens and verifies the object while the
// fixture handle is live, acknowledges on stdin, and the host then deletes the
// verified object through its own handle.
func TestRunSelfTestFixture_AttestedHandshake(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe")
	token := strings.Repeat("ab", selftestTokenLength/2)
	ackR, ackW, err := os.Pipe()
	if err != nil {
		t.Fatalf("create acknowledgment pipe: %v", err)
	}
	defer func() { _ = ackR.Close() }()
	defer func() { _ = ackW.Close() }()
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatalf("create stderr pipe: %v", err)
	}
	defer func() { _ = stderrR.Close() }()

	var stdout bytes.Buffer
	done := make(chan int, 1)
	go func() {
		defer func() { _ = stderrW.Close() }()
		done <- runSelfTestFixture([]string{"write", path, selftestAttestArg + token}, &stdout, stderrW, ackR, os.OpenFile)
	}()

	line, err := bufio.NewReader(stderrR).ReadString('\n')
	if err != nil {
		t.Fatalf("read the attestation frame: %v", err)
	}
	identity, err := parseSelftestAttestFrame(strings.TrimSuffix(line, "\n"), token)
	if err != nil {
		t.Fatalf("parse the attestation frame %q: %v", line, err)
	}
	hold, err := holdSelftestFixture(path, identity)
	if err != nil {
		t.Fatalf("verify the attested object while the fixture runs: %v", err)
	}
	if _, err := ackW.Write([]byte{selftestAckByte}); err != nil {
		t.Fatalf("acknowledge the fixture: %v", err)
	}
	if code := <-done; code != 0 {
		t.Fatalf("fixture exit = %d, want 0; stdout = %q", code, stdout.String())
	}
	if got, want := stdout.String(), "steiner-selftest attempted=1 created=1 err=0\n"; got != want {
		t.Fatalf("stdout = %q, want the unchanged result line %q", got, want)
	}
	if err := hold.Remove(); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fixture entry still exists (err %v), want it removed through the verified handle", err)
	}
}

func TestRunSelfTestFixture_AttestedDeniedCreate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "probe")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		t.Fatalf("seed existing entry: %v", err)
	}
	token := strings.Repeat("cd", selftestTokenLength/2)
	var stdout, stderr bytes.Buffer
	code := runSelfTestFixture([]string{"write", path, selftestAttestArg + token}, &stdout, &stderr, strings.NewReader(""), os.OpenFile)
	if code != 0 {
		t.Fatalf("exit = %d, want 0 for a denied create", code)
	}
	if got := stdout.String(); !strings.Contains(got, "created=0 err=") || strings.Count(got, "\n") != 1 {
		t.Fatalf("stdout = %q, want the denial line", got)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want no attestation for a denied create", stderr.String())
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "keep" {
		t.Fatalf("existing entry = %q, %v; want it untouched", data, err)
	}
}
