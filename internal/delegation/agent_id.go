package delegation

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
)

// errAgentIDExhausted reports that the child ID space is spent. Minting must
// fail instead of wrapping, because a wrapped ID would duplicate a live child.
var errAgentIDExhausted = errors.New("child agent ID space exhausted")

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

// ReserveAgentID mints the child agent ID for a spawning delegation tool call
// from this supervisor's own sequence. The parent's ordered tool-queue phase
// calls it once per call, in emission order, before any concurrent handler
// runs, so each child binds to its parent call's position rather than to
// handler execution order. It returns "" for calls that spawn no new child:
// follow_up resumes an existing agent under its original ID. It also returns
// "" when this supervisor's ID space is exhausted; the handler then fails
// through mintAgentID rather than reusing an ID.
func (s *Supervisor) ReserveAgentID(toolName string) string {
	if toolName != SubAgentToolName {
		return ""
	}
	id, err := s.mintAgentID()
	if err != nil {
		return ""
	}
	return id
}

// mintAgentID mints the next child ID from this supervisor's sequence. Each
// runtime epoch owns its sequence, so a replacement supervisor starts at
// child-1 and only a ledger seeded into this receiver raises its floor.
func (s *Supervisor) mintAgentID() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mintAgentIDLocked()
}

// mintAgentIDLocked mints the next child ID. It returns errAgentIDExhausted
// once the sequence reaches MaxUint64, so child-MaxUint64 is the last valid ID
// and no earlier ID is ever reused. It must run with Supervisor.mu held.
func (s *Supervisor) mintAgentIDLocked() (string, error) {
	if s.agentSeq == math.MaxUint64 {
		return "", errAgentIDExhausted
	}
	s.agentSeq++
	return fmt.Sprintf("child-%d", s.agentSeq), nil
}

// advanceAgentSeq raises this supervisor's sequence to at least floor, never
// lowering it, so repeated ledger seeds converge on the highest floor and a
// stream of reservations never replays a minted ID.
func (s *Supervisor) advanceAgentSeq(floor uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advanceAgentSeqLocked(floor)
}

// advanceAgentSeqLocked raises the sequence to at least floor. It must run with
// Supervisor.mu held.
func (s *Supervisor) advanceAgentSeqLocked(floor uint64) {
	s.agentSeq = max(s.agentSeq, floor)
}
