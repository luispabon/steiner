package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/luispabon/steiner/internal/config"
)

const (
	attachTestBashPath = `C:\Program Files\Git\bin\bash.exe`
	attachTestRoot     = `C:\Users\me\AppData\Local\steiner\mxc`
	attachTestRunDir   = attachTestRoot + `\run\0123456789abcdef`
)

// attachTestHeldFile is a fake protected hold that counts its closes, so a
// second close through a stale availability copy stays visible.
type attachTestHeldFile struct {
	path    string
	err     error
	closes  int
	onClose func()
}

func (f *attachTestHeldFile) Path() string { return f.path }

func (f *attachTestHeldFile) Close() error {
	f.closes++
	if f.onClose != nil {
		f.onClose()
	}
	return f.err
}

// attachTestCloser is a fake session desktop that counts its closes.
type attachTestCloser struct {
	err     error
	closes  int
	onClose func()
}

func (c *attachTestCloser) Close() error {
	c.closes++
	if c.onClose != nil {
		c.onClose()
	}
	return c.err
}

// attachTestLiveness stands in for the held tmp dir liveness lock.
type attachTestLiveness struct{ released int }

func (l *attachTestLiveness) Release() error    { l.released++; return nil }
func (l *attachTestLiveness) Unsupported() bool { return false }
func (l *attachTestLiveness) Warning() string   { return "" }

// attachTestFiles collects the fakes of one runtime.
type attachTestFiles struct {
	launcher *attachTestHeldFile
	helper   *attachTestHeldFile
	desktop  *attachTestCloser
}

func (f attachTestFiles) assertCloses(t *testing.T, want int) {
	t.Helper()
	if f.launcher.closes != want || f.helper.closes != want || f.desktop.closes != want {
		t.Errorf("closes = launcher %d, helper %d, desktop %d; want %d each",
			f.launcher.closes, f.helper.closes, f.desktop.closes, want)
	}
}

// attachTestSession creates a session whose tmp dir exists and holds the
// complete tmp lock ownership startup adopts before the attach. Its lock
// directory is a real temporary directory: the Windows teardown locks a
// coordination file there, so a nonexistent path would fail it.
func attachTestSession(t *testing.T) (*Sandbox, *attachTestLiveness, string) {
	t.Helper()
	root := t.TempDir()
	tmpDir := filepath.Join(root, ".steiner", "tmp", "sandbox-tmp", "0123456789abcdef")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		t.Fatalf("create session tmp dir: %v", err)
	}
	s := New(config.SandboxConfig{Enabled: true}, config.PermissionsConfig{}, root, root, "", tmpDir)
	owner, err := os.Open(tmpDir)
	if err != nil {
		t.Fatalf("open session tmp dir: %v", err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	liveness := &attachTestLiveness{}
	s.tmpLock = owner
	s.tmpLiveness = liveness
	s.tmpLocksDir = t.TempDir()
	return s, liveness, tmpDir
}

// attachTestRuntime builds a complete runtime whose coordination locks live in
// locksDir, the real lock directory its Sandbox adopted.
func attachTestRuntime(locksDir string) (*mxcRuntime, attachTestFiles) {
	files := attachTestFiles{
		launcher: &attachTestHeldFile{path: attachTestRoot + `\1.2.0\wxc-exec.exe`},
		helper:   &attachTestHeldFile{path: attachTestRoot + `\helper\0123456789ab\steiner.exe`},
		desktop:  &attachTestCloser{},
	}
	rt := &mxcRuntime{
		files: mxcLaunchFiles{
			Dir:      attachTestRoot,
			RunDir:   attachTestRunDir,
			LocksDir: locksDir,
			Launcher: files.launcher,
			Helper:   files.helper,
			own:      &launchOwnership{files: []heldFile{files.launcher, files.helper}},
		},
		desktop:       `WinSta0\steiner-sbx-4242`,
		desktopCloser: files.desktop,
		gitRoot:       `C:\Program Files\Git`,
		parentPID:     4242,
		parentCreated: 9876543210,
	}
	return rt, files
}

func TestAttachAvailabilityFromCheckPlatform(t *testing.T) {
	s, _, _ := attachTestSession(t)
	fakes := newAvailabilityFakes()
	fakes.staged.LocksDir = s.tmpLocksDir
	opts := availabilityTestOptions()
	a, err := checkPlatform(context.Background(), opts, fakes.deps())
	if err != nil {
		t.Fatalf("checkPlatform: %v", err)
	}

	if err := s.AttachAvailability(a); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}
	if a.rt.bashPath != opts.BashPath {
		t.Errorf("runtime bash path = %q, want %q", a.rt.bashPath, opts.BashPath)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Availability.Close after the transfer = %v, want the no-op", err)
	}
	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if fakes.launcher.closes != 1 || fakes.helper.closes != 1 || fakes.closer.closes != 1 {
		t.Errorf("closes = launcher %d, helper %d, desktop %d; want 1 each",
			fakes.launcher.closes, fakes.helper.closes, fakes.closer.closes)
	}
}

func TestAttachAvailabilityAcceptsEmptyBashPath(t *testing.T) {
	s, liveness, tmpDir := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	a := Availability{rt: rt}

	if err := s.AttachAvailability(a); err != nil {
		t.Fatalf("AttachAvailability with an undiscovered bash path: %v", err)
	}
	if s.mxc != rt {
		t.Fatalf("attached runtime = %p, want %p", s.mxc, rt)
	}
	if rt.bashPath != "" {
		t.Errorf("runtime bash path = %q, want it stored empty", rt.bashPath)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Availability.Close after the transfer = %v, want the no-op", err)
	}
	files.assertCloses(t, 0)

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	files.assertCloses(t, 1)
	if liveness.released != 1 {
		t.Errorf("liveness releases = %d, want 1", liveness.released)
	}
	if _, err := os.Lstat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("session tmp dir survived Cleanup, stat error = %v", err)
	}
}

func TestAttachAvailabilityTakesOwnershipOnce(t *testing.T) {
	s, liveness, tmpDir := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	a := Availability{rt: rt, bashPath: attachTestBashPath}

	if err := s.AttachAvailability(a); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}
	if s.mxc != rt {
		t.Fatalf("attached runtime = %p, want %p", s.mxc, rt)
	}
	if rt.bashPath != attachTestBashPath {
		t.Errorf("runtime bash path = %q, want %q", rt.bashPath, attachTestBashPath)
	}
	if err := s.AttachAvailability(a); err == nil || !strings.Contains(err.Error(), "already has an attached runtime") {
		t.Fatalf("second AttachAvailability error = %v, want the attached-runtime refusal", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Availability.Close after the transfer = %v, want the no-op", err)
	}
	files.assertCloses(t, 0)

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	files.assertCloses(t, 1)
	if liveness.released != 1 {
		t.Errorf("liveness releases = %d, want 1", liveness.released)
	}
	if _, err := os.Lstat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("session tmp dir survived Cleanup, stat error = %v", err)
	}
	if err := s.Cleanup(); err != nil {
		t.Errorf("second Cleanup = %v, want nil", err)
	}
	files.assertCloses(t, 1)
}

func TestAttachAvailabilityRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Sandbox, *mxcRuntime, *Availability)
		want   string
	}{
		{
			name:   "empty availability",
			mutate: func(_ *Sandbox, _ *mxcRuntime, a *Availability) { a.rt = nil },
			want:   "availability is empty",
		},
		{
			name:   "lock directory not adopted",
			mutate: func(s *Sandbox, _ *mxcRuntime, _ *Availability) { s.tmpLocksDir = "" },
			want:   "lock directory is not adopted",
		},
		{
			name:   "owner handle missing",
			mutate: func(s *Sandbox, _ *mxcRuntime, _ *Availability) { s.tmpLock = nil },
			want:   "ownership is incomplete",
		},
		{
			name:   "liveness lock missing",
			mutate: func(s *Sandbox, _ *mxcRuntime, _ *Availability) { s.tmpLiveness = nil },
			want:   "ownership is incomplete",
		},
		{
			name:   "lock directory mismatch",
			mutate: func(_ *Sandbox, rt *mxcRuntime, _ *Availability) { rt.files.LocksDir = `C:\unrelated-locks` },
			want:   "is not the adopted",
		},
		{
			name:   "closed sandbox",
			mutate: func(s *Sandbox, _ *mxcRuntime, _ *Availability) { s.tmpClosed = true },
			want:   errSandboxClosed.Error(),
		},
		{
			name:   "missing run directory",
			mutate: func(_ *Sandbox, rt *mxcRuntime, _ *Availability) { rt.files.RunDir = "" },
			want:   "launch directories are incomplete",
		},
		{
			name:   "missing held helper",
			mutate: func(_ *Sandbox, rt *mxcRuntime, _ *Availability) { rt.files.Helper = nil },
			want:   "held launch files are incomplete",
		},
		{
			name:   "missing desktop hold",
			mutate: func(_ *Sandbox, rt *mxcRuntime, _ *Availability) { rt.desktopCloser = nil },
			want:   "session desktop is not held",
		},
		{
			name:   "missing process identity",
			mutate: func(_ *Sandbox, rt *mxcRuntime, _ *Availability) { rt.parentCreated = 0 },
			want:   "process identity is incomplete",
		},
		{
			name:   "desktop outside WinSta0",
			mutate: func(_ *Sandbox, rt *mxcRuntime, _ *Availability) { rt.desktop = `WinSta1\steiner-sbx-4242` },
			want:   "is not WinSta0",
		},
		{
			name: "private station with a desktop",
			mutate: func(_ *Sandbox, rt *mxcRuntime, _ *Availability) {
				rt.privateStation = true
			},
			want: "private station path",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, _, _ := attachTestSession(t)
			rt, files := attachTestRuntime(s.tmpLocksDir)
			a := Availability{rt: rt, bashPath: attachTestBashPath}
			tc.mutate(s, rt, &a)

			err := s.AttachAvailability(a)
			if err == nil {
				t.Fatal("AttachAvailability accepted an incomplete availability")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("AttachAvailability error %q does not contain %q", err, tc.want)
			}
			if s.mxc != nil {
				t.Error("a refused availability was attached")
			}
			if a.rt == nil {
				return
			}
			// The coordinator that was refused still owns the resources.
			if err := a.Close(); err != nil {
				t.Fatalf("Availability.Close after the refusal = %v", err)
			}
			if files.launcher.closes != 1 || files.helper.closes != 1 {
				t.Errorf("held launch file closes = launcher %d, helper %d; want 1 each", files.launcher.closes, files.helper.closes)
			}
			wantDesktop := 0
			if a.rt.desktopCloser != nil {
				wantDesktop = 1
			}
			if files.desktop.closes != wantDesktop {
				t.Errorf("desktop closes = %d, want %d", files.desktop.closes, wantDesktop)
			}
		})
	}
}

func TestAttachAvailabilityRefusesSecondRuntime(t *testing.T) {
	s, _, _ := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	if err := s.AttachAvailability(Availability{rt: rt, bashPath: attachTestBashPath}); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}
	other, otherFiles := attachTestRuntime(s.tmpLocksDir)
	otherAvailability := Availability{rt: other, bashPath: attachTestBashPath}

	err := s.AttachAvailability(otherAvailability)
	if err == nil || !strings.Contains(err.Error(), "already has an attached runtime") {
		t.Fatalf("second runtime AttachAvailability error = %v, want the attached-runtime refusal", err)
	}
	if s.mxc != rt {
		t.Error("the refused runtime replaced the attached one")
	}
	otherFiles.assertCloses(t, 0)
	if err := otherAvailability.Close(); err != nil {
		t.Fatalf("Availability.Close after the refusal = %v", err)
	}
	otherFiles.assertCloses(t, 1)
	files.assertCloses(t, 0)
}

func TestAttachAvailabilityRefusesConsumedAvailability(t *testing.T) {
	first, _, _ := attachTestSession(t)
	second, _, _ := attachTestSession(t)
	// Both sessions adopt one lock directory, so the refusal comes from the
	// consumed availability rather than from a lock directory mismatch.
	second.tmpLocksDir = first.tmpLocksDir
	rt, files := attachTestRuntime(first.tmpLocksDir)
	a := Availability{rt: rt, bashPath: attachTestBashPath}
	if err := first.AttachAvailability(a); err != nil {
		t.Fatalf("first AttachAvailability: %v", err)
	}

	if err := second.AttachAvailability(a); !errors.Is(err, errMXCAvailabilityAttached) {
		t.Fatalf("second AttachAvailability error = %v, want errMXCAvailabilityAttached", err)
	}
	if second.mxc != nil {
		t.Error("a consumed availability was attached to a second sandbox")
	}
	files.assertCloses(t, 0)
	if err := first.Cleanup(); err != nil {
		t.Fatalf("Cleanup of the owning sandbox: %v", err)
	}
	files.assertCloses(t, 1)
}

func TestAttachAvailabilityRefusesClosedAvailability(t *testing.T) {
	s, _, _ := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	a := Availability{rt: rt, bashPath: attachTestBashPath}
	if err := a.Close(); err != nil {
		t.Fatalf("Availability.Close: %v", err)
	}

	if err := s.AttachAvailability(a); !errors.Is(err, errMXCAvailabilityClosed) {
		t.Fatalf("AttachAvailability error = %v, want errMXCAvailabilityClosed", err)
	}
	if s.mxc != nil {
		t.Error("a closed availability was attached")
	}
	files.assertCloses(t, 1)
}

func TestAttachAvailabilityStaleCopyCloseIsNoOp(t *testing.T) {
	s, liveness, tmpDir := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	a := Availability{rt: rt, bashPath: attachTestBashPath}
	if err := s.AttachAvailability(a); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}

	stale := a
	if err := stale.Close(); err != nil {
		t.Fatalf("Close through a stale copy = %v, want the no-op", err)
	}
	files.assertCloses(t, 0)
	if liveness.released != 0 {
		t.Errorf("a stale copy released the adopted tmp lock %d time(s)", liveness.released)
	}

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	files.assertCloses(t, 1)
	if liveness.released != 1 {
		t.Errorf("liveness releases = %d, want 1", liveness.released)
	}
	if _, err := os.Lstat(tmpDir); !os.IsNotExist(err) {
		t.Errorf("session tmp dir survived Cleanup, stat error = %v", err)
	}
}

func TestCleanupClosesLaunchFilesAfterTmpDir(t *testing.T) {
	s, _, tmpDir := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	var events []string
	tmpSeen := map[string]bool{}
	record := func(name string) {
		_, err := os.Lstat(tmpDir)
		tmpSeen[name] = err == nil
		events = append(events, name)
	}
	files.helper.onClose = func() { record("helper") }
	files.launcher.onClose = func() { record("launcher") }
	files.desktop.onClose = func() { record("desktop") }
	if err := s.AttachAvailability(Availability{rt: rt, bashPath: attachTestBashPath}); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}

	if err := s.Cleanup(); err != nil {
		t.Fatalf("Cleanup: %v", err)
	}
	if want := []string{"helper", "launcher", "desktop"}; !slices.Equal(events, want) {
		t.Errorf("teardown order = %v, want %v", events, want)
	}
	for name, exists := range tmpSeen {
		if exists {
			t.Errorf("%s closed while the session tmp dir still existed", name)
		}
	}
}

func TestCleanupJoinsLaunchCloseFailures(t *testing.T) {
	s, _, tmpDir := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	files.launcher.err = errors.New("launcher handle busy")
	files.desktop.err = errors.New("desktop handle busy")
	if err := s.AttachAvailability(Availability{rt: rt, bashPath: attachTestBashPath}); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}

	err := s.Cleanup()
	if err == nil {
		t.Fatal("Cleanup hid the launch-file and desktop close failures")
	}
	if !errors.Is(err, ErrSandboxCleanup) {
		t.Errorf("Cleanup error %v is not a hard cleanup failure", err)
	}
	for _, want := range []string{"launcher handle busy", "close session desktop", "desktop handle busy"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Cleanup error %q does not contain %q", err, want)
		}
	}
	files.assertCloses(t, 1)
	if _, statErr := os.Lstat(tmpDir); !os.IsNotExist(statErr) {
		t.Errorf("session tmp dir survived Cleanup, stat error = %v", statErr)
	}
}

func TestCleanupKeepsLiveSealAndStaysTerminal(t *testing.T) {
	s, _, tmpDir := attachTestSession(t)
	rt, files := attachTestRuntime(s.tmpLocksDir)
	if err := s.AttachAvailability(Availability{rt: rt, bashPath: attachTestBashPath}); err != nil {
		t.Fatalf("AttachAvailability: %v", err)
	}
	cmd := exec.CommandContext(context.Background(), "true")
	released := 0
	if _, err := s.admitMXC(); err != nil {
		t.Fatalf("admitMXC: %v", err)
	}
	s.trackMXCRelease(cmd, func() error { released++; return nil })

	err := s.Cleanup()
	if err == nil {
		t.Fatal("Cleanup closed a runtime whose sealed policy is still in use")
	}
	if !errors.Is(err, ErrSandboxCleanup) {
		t.Errorf("Cleanup error %v is not a hard cleanup failure", err)
	}
	if !strings.Contains(err.Error(), "1 MXC owner") {
		t.Errorf("Cleanup error %q does not name the unresolved owner", err)
	}
	files.assertCloses(t, 0)
	if released != 0 {
		t.Error("Cleanup released a sealed policy that a running command still uses")
	}
	if s.mxc != rt {
		t.Error("Cleanup dropped the attached runtime instead of staying on the MXC route")
	}
	if _, statErr := os.Lstat(tmpDir); statErr != nil {
		t.Errorf("Cleanup removed the tmp dir a live command still needs: %v", statErr)
	}

	s.ReleaseCommandResources(cmd)
	if released != 1 {
		t.Errorf("policy releases after the command wait = %d, want 1", released)
	}
	files.assertCloses(t, 1)
	if _, statErr := os.Lstat(tmpDir); !os.IsNotExist(statErr) {
		t.Errorf("the last owner did not remove the tmp dir, stat error = %v", statErr)
	}
	wrapped, wrapErr := s.WrapCommandModeEnv(exec.CommandContext(context.Background(), "true"), false, nil)
	if wrapErr == nil || wrapped != nil {
		t.Fatalf("wrap after Cleanup = (%v, %v), want the closed-sandbox refusal", wrapped, wrapErr)
	}
	if !errors.Is(wrapErr, errSandboxClosed) {
		t.Errorf("wrap after Cleanup error = %v, want errSandboxClosed", wrapErr)
	}
	if err := s.Cleanup(); err != nil {
		t.Errorf("Cleanup after the recorded teardown = %v, want the recorded nil", err)
	}
	files.assertCloses(t, 1)
}
