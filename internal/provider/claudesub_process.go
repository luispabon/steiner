package provider

import (
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// claudeSubScannerMaxBytes bounds one stdout JSON line. It is a variable so the
// reader's ceiling is directly testable.
var claudeSubScannerMaxBytes = 64 << 20 // 64 MiB

// claudeSubMaxSendBytes bounds one stdin JSON line. It is a variable so the
// send ceiling is directly testable.
var claudeSubMaxSendBytes = 64 << 20 // 64 MiB

const (
	claudeSubEventBuffer     = 256
	claudeSubStderrTailBytes = 8 << 10 // last 8 KiB of stderr
)

// claudeSubCloseGrace bounds two things in the coordinator: how long it waits
// for the CLI to exit on its own after stdin EOF before terminating the tree,
// and how long it lets the readers drain after tree termination before
// force-closing the owned read handles. Tests shorten it.
var claudeSubCloseGrace = 5 * time.Second

// claudeSubObserverPoll bounds how long a stopped platform exit observer takes
// to notice its stop signal; it never affects correctness.
const claudeSubObserverPoll = 200 * time.Millisecond

// claudeSubExitObserver reports that a process has exited without reaping it,
// so the coordinator can still terminate the tree and then reap exactly once.
// Platform files implement it (pidfd on Linux/Android, kqueue EVFILT_PROC on
// the BSDs, WaitForSingleObject on Windows).
type claudeSubExitObserver interface {
	// exited is closed once the observed process has exited.
	exited() <-chan struct{}
	// close releases the observer. It is safe to call more than once.
	close()
}

// claudeSubChild is a launched child process owned by the lifecycle
// coordinator. Platform launch files implement it. Only the coordinator calls
// terminateTree and wait, exactly once each and in that order.
type claudeSubChild interface {
	// exited reports a non-reaping observation of the child's exit.
	exited() <-chan struct{}
	// terminateTree kills the child's whole process tree. It is safe while the
	// child is unreaped and must never be called after wait. ESRCH-equivalent
	// "nothing left" outcomes are success; any other error is a terminal
	// cleanup error.
	terminateTree() error
	// wait reaps the child and reports its exit.
	wait() error
	// close releases platform resources after wait.
	close()
}

// claudeSubLaunchSpec describes one child launch. The pipe fields are the
// child-side ends the parent hands to the platform launcher; the parent closes
// its own copies right after launch returns.
type claudeSubLaunchSpec struct {
	Path   string
	Args   []string
	Env    []string
	Dir    string
	Stdin  *os.File
	Stdout *os.File
	Stderr *os.File
}

// claudeSubLauncher starts a child process from spec. Platform files assign the
// real launcher; tests replace it to drive the coordinator with a fake child.
type claudeSubLauncher func(spec claudeSubLaunchSpec) (claudeSubChild, error)

// claudeSubProcess is the production claudeSubConn. It owns both ends of the
// child's stdin/stdout/stderr pipes, so a forced shutdown can close the read
// handles directly instead of waiting for pipe EOF, and it never depends on
// pipe EOF to reap the child. Four goroutines run per process: a stdout reader,
// a stderr drainer, a writer and the exit observer. One coordinator (started
// once) is the only code that terminates the tree and reaps the child.
type claudeSubProcess struct {
	child claudeSubChild

	stdin  *os.File // stdin write end owned by us
	stdout *os.File // stdout read end owned by us
	stderr *os.File // stderr read end owned by us

	events     chan claudeSubEvent
	stderrTail *claudeSubStderrTail
	recorder   *claudeSubStdoutRecorder

	// grace is captured at spawn so the coordinator never reads the package
	// variable concurrently with a test that shortens it.
	grace time.Duration

	sendMu     sync.Mutex
	sendCond   *sync.Cond
	sendQueue  [][]byte
	sendClosed bool

	startOnce sync.Once
	started   chan struct{} // closed when the coordinator starts
	stopping  chan struct{} // closed when the coordinator stops the queues
	terminal  chan struct{} // closed when the coordinator finishes

	// forced is closed once when forced teardown is armed: the coordinator then
	// skips its grace intervals so terminal cleanup fits a caller's deadline.
	forced    chan struct{}
	forceOnce sync.Once

	handlesOnce sync.Once

	readersLeft atomic.Int32
	readersDone chan struct{}
	writerDone  chan struct{}

	errMu      sync.Mutex
	err        error
	waitErr    error
	rootErr    error
	scanErr    error
	writeErr   error
	cleanupErr error // terminal cleanup error, published before terminal closes
}
