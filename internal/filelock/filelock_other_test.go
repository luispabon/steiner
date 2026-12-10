//go:build (!unix && !windows) || aix

package filelock

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestAcquireUnsupportedOnThisPlatform(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")
	for attempt := 1; attempt <= 2; attempt++ {
		lock, err := Acquire(context.Background(), path)
		if err != nil {
			t.Fatalf("attempt %d Acquire() error = %v, want nil on a platform without flock", attempt, err)
		}
		if !lock.Unsupported() {
			t.Errorf("attempt %d Unsupported() = false, want true on a platform without flock", attempt)
		}
		if got := lock.Warning(); got == "" {
			t.Errorf("attempt %d Warning() = \"\", want a message for every unsupported lock", attempt)
		}
		if err := lock.Release(); err != nil {
			t.Errorf("attempt %d Release() error = %v", attempt, err)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("lock file created on an unsupported platform: %v", err)
	}
}

func TestTryAcquireExistingOnThisPlatform(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.json.lock")

	lock, err := TryAcquireExisting(path)
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("TryAcquireExisting() for a missing lock file error = %v, want fs.ErrNotExist", err)
	}
	if lock != nil {
		t.Errorf("TryAcquireExisting() lock = %v, want nil for a missing lock file", lock)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lock file created by TryAcquireExisting: %v", err)
	}

	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("write lock file: %v", err)
	}
	lock, err = TryAcquireExisting(path)
	if err != nil {
		t.Fatalf("TryAcquireExisting() error = %v, want nil on a platform without flock", err)
	}
	if !lock.Unsupported() {
		t.Error("Unsupported() = false, want true on a platform without flock")
	}
	if got := lock.Warning(); got == "" {
		t.Error("Warning() = \"\", want a message for every unsupported lock")
	}
	if err := lock.Release(); err != nil {
		t.Errorf("Release() error = %v", err)
	}
}
