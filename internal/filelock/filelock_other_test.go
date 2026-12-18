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

func TestNewLockFunctionsUnsupportedOnThisPlatform(t *testing.T) {
	tests := []struct {
		name string
		call func(string) (*Lock, error)
	}{
		{name: "AcquireShared", call: func(path string) (*Lock, error) { return AcquireShared(context.Background(), path) }},
		{name: "TryAcquire", call: TryAcquire},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "index.json.lock")
			lock, err := tt.call(path)
			if err != nil {
				t.Fatalf("%s() error = %v, want nil on a platform without flock", tt.name, err)
			}
			if !lock.Unsupported() {
				t.Errorf("%s() Unsupported() = false, want true on a platform without flock", tt.name)
			}
			if got := lock.Warning(); got == "" {
				t.Errorf("%s() Warning() = \"\", want a message for every unsupported lock", tt.name)
			}
			if err := lock.Release(); err != nil {
				t.Errorf("%s() Release() error = %v", tt.name, err)
			}
			if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("%s() created a lock file: %v", tt.name, err)
			}
		})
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
