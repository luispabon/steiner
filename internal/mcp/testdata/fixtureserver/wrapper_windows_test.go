//go:build windows

package fixtureserver

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeSource(t *testing.T, dir string) (string, []byte) {
	t.Helper()
	data := []byte("MZ fake test executable\x00bytes\n")
	path := filepath.Join(dir, "source.exe")
	if err := os.WriteFile(path, data, 0o755); err != nil {
		t.Fatalf("write source: %v", err)
	}
	return path, data
}

func TestWriteWrapperWindowsCopiesExecutable(t *testing.T) {
	dir := t.TempDir()
	src, data := writeSource(t, dir)

	path, env, err := WriteWrapper(dir, "fixtureserver", Env, src)
	if err != nil {
		t.Fatalf("WriteWrapper: %v", err)
	}
	wantPath := filepath.Join(dir, "fixtureserver.exe")
	if path != wantPath {
		t.Errorf("path = %q, want %q", path, wantPath)
	}
	if len(env) != 1 || env[0] != Env+"=1" {
		t.Errorf("env = %q, want [%q]", env, Env+"=1")
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read copy: %v", err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("copy bytes = %q, want %q", got, data)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat copy: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Errorf("copy mode = %v, want regular file", info.Mode())
	}
}

func TestWriteWrapperWindowsMissingSource(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "absent.exe")

	path, env, err := WriteWrapper(dir, "fixtureserver", Env, src)
	if err == nil {
		t.Fatal("WriteWrapper with missing source: want error, got nil")
	}
	if path != "" || env != nil {
		t.Errorf("path = %q, env = %q; want empty path and nil env", path, env)
	}
	assertNoArtifact(t, dir)
}

func TestWriteWrapperWindowsExistingDestination(t *testing.T) {
	dir := t.TempDir()
	src, _ := writeSource(t, dir)
	existing := filepath.Join(dir, "fixtureserver.exe")
	original := []byte("keep me")
	if err := os.WriteFile(existing, original, 0o644); err != nil {
		t.Fatalf("write existing destination: %v", err)
	}

	path, env, err := WriteWrapper(dir, "fixtureserver", Env, src)
	if err == nil {
		t.Fatal("WriteWrapper over existing destination: want error, got nil")
	}
	if path != "" || env != nil {
		t.Errorf("path = %q, env = %q; want empty path and nil env", path, env)
	}
	got, err := os.ReadFile(existing)
	if err != nil {
		t.Fatalf("read existing destination: %v", err)
	}
	if !bytes.Equal(got, original) {
		t.Errorf("existing destination = %q, want untouched %q", got, original)
	}
}

func TestWriteWrapperWindowsCopyFailureLeavesNoArtifact(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source-dir")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatalf("create source dir: %v", err)
	}

	// Windows opens directories as files, so the destination is created and the
	// copy, not the open, fails; the assertion below pins that branch.
	path, env, err := WriteWrapper(dir, "fixtureserver", Env, src)
	if err == nil {
		t.Fatal("WriteWrapper from directory: want error, got nil")
	}
	if !strings.Contains(err.Error(), "copy wrapper") {
		t.Fatalf("error = %v, want copy wrapper failure", err)
	}
	if path != "" || env != nil {
		t.Errorf("path = %q, env = %q; want empty path and nil env", path, env)
	}
	assertNoArtifact(t, dir)
}

func TestDiscardPartialWrapperRemovesFile(t *testing.T) {
	dir := t.TempDir()
	artifact := filepath.Join(dir, "fixtureserver.exe")
	if err := os.WriteFile(artifact, []byte("partial"), 0o644); err != nil {
		t.Fatalf("write artifact: %v", err)
	}
	cause := errors.New("copy wrapper: boom")

	err := discardPartialWrapper(artifact, nil, cause)
	if !errors.Is(err, cause) {
		t.Errorf("error = %v, want %v", err, cause)
	}
	assertNoArtifact(t, dir)
}

func TestDiscardPartialWrapperJoinsCleanupErrors(t *testing.T) {
	dir := t.TempDir()
	artifact := filepath.Join(dir, "fixtureserver.exe")
	if err := os.Mkdir(artifact, 0o755); err != nil {
		t.Fatalf("create artifact dir: %v", err)
	}
	// Non-empty directories cannot be removed, forcing the removal error.
	if err := os.WriteFile(filepath.Join(artifact, "inner"), []byte("x"), 0o644); err != nil {
		t.Fatalf("write inner file: %v", err)
	}
	closed, err := os.CreateTemp(dir, "closed")
	if err != nil {
		t.Fatalf("create temp file: %v", err)
	}
	if err := closed.Close(); err != nil {
		t.Fatalf("close temp file: %v", err)
	}
	cause := errors.New("copy wrapper: boom")

	err = discardPartialWrapper(artifact, closed, cause)
	if !errors.Is(err, cause) {
		t.Errorf("error = %v, want it to wrap %v", err, cause)
	}
	if !errors.Is(err, os.ErrClosed) {
		t.Errorf("error = %v, want it to join the close error %v", err, os.ErrClosed)
	}
	if !strings.Contains(err.Error(), "remove partial wrapper") {
		t.Errorf("error = %v, want it to report the removal failure", err)
	}
}

func assertNoArtifact(t *testing.T, dir string) {
	t.Helper()
	artifact := filepath.Join(dir, "fixtureserver.exe")
	if _, err := os.Stat(artifact); !os.IsNotExist(err) {
		t.Errorf("stat artifact %s: err = %v, want not exist", artifact, err)
	}
}
