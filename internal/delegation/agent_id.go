package delegation

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

// agentCounter is a process-local monotonic counter for agent ID generation.
var agentCounter atomic.Uint64

// idGen is the agent ID generator; tests may override for determinism.
var idGen = func() string {
	return fmt.Sprintf("child-%d", agentCounter.Add(1))
}

// processHashMu guards processHashValue generation and reads.
var processHashMu sync.Mutex

// processHashValue stores the generated process hash, once successfully generated.
var processHashValue string

// randRead is the entropy source used to generate the process hash; tests
// may override it to simulate entropy-source failures.
var randRead = rand.Read

// getProcessHash returns the process-level identity hash, generating it on
// first successful call. A transient entropy-source failure is not cached,
// so a later call may succeed.
func getProcessHash() (string, error) {
	processHashMu.Lock()
	defer processHashMu.Unlock()

	if processHashValue != "" {
		return processHashValue, nil
	}

	b := make([]byte, 4)
	if _, err := randRead(b); err != nil {
		return "", fmt.Errorf("generate process hash: %w", err)
	}
	processHashValue = hex.EncodeToString(b)
	return processHashValue, nil
}

// resetProcessHashForTesting resets the process hash, allowing tests to simulate
// a new process. This is unexported and only for testing.
func resetProcessHashForTesting() {
	processHashMu.Lock()
	defer processHashMu.Unlock()
	processHashValue = ""
}

// resetAgentCounterForTesting resets the agent ID counter for tests.
func resetAgentCounterForTesting() {
	agentCounter.Store(0)
}

// ParseAgentSeq parses a child agent ID of the form "child-N" and returns N.
// N must be canonical decimal (no sign, no leading zeros) and at least 1; any
// other id reports ok=false.
func ParseAgentSeq(id string) (uint64, bool) {
	digits, ok := strings.CutPrefix(id, "child-")
	if !ok || digits == "" || (len(digits) > 1 && digits[0] == '0') {
		return 0, false
	}
	seq, err := strconv.ParseUint(digits, 10, 64)
	if err != nil || seq == 0 {
		return 0, false
	}
	return seq, true
}

// advanceAgentCounter raises the agent ID counter to at least floor, never
// lowering it. Concurrent callers converge on the highest floor requested.
func advanceAgentCounter(floor uint64) {
	for {
		current := agentCounter.Load()
		if current >= floor || agentCounter.CompareAndSwap(current, floor) {
			return
		}
	}
}

func generateAgentID() string {
	return idGen()
}

// ReserveDelegationAgentID mints the child agent ID for a spawning delegation
// tool call. The parent's ordered tool-queue phase calls it once per call, in
// emission order, before any concurrent handler runs, so each child binds to
// its parent call's position rather than to handler execution order. It returns
// "" for calls that spawn no new child: follow_up resumes an existing agent
// under its original ID.
func ReserveDelegationAgentID(toolName string) string {
	if toolName != SubAgentToolName {
		return ""
	}
	return generateAgentID()
}
