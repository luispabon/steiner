package interactive

import (
	"errors"
	"fmt"

	"github.com/luispabon/steiner/internal/agent"
	"github.com/luispabon/steiner/internal/output"
)

// refuseRunInProgress surfaces errRunInProgress as an overlay notice and error.
func (s *Session) refuseRunInProgress(action string) error {
	s.events.Emit(output.NewOverlayReportEvent("Context Report", fmt.Sprintf("%s: %s", action, errRunInProgress)))
	return fmt.Errorf("%s: %w", action, errRunInProgress)
}

// loadSessionGuardLocked checks run, compaction, queued-prompt, admission, and
// pending sub-agent guards before a saved session replaces the current one.
func (s *Session) loadSessionGuardLocked() error {
	return s.replacementGuardLocked("load session")
}

func (s *Session) reportReplacementGuardError(action string, err error) error {
	if errors.Is(err, errRunInProgress) {
		return s.refuseRunInProgress(action)
	}
	s.events.Emit(output.NewOverlayReportEvent("Context Report", err.Error()))
	return err
}

func (s *Session) pendingRefusalLocked(action string) error {
	return pendingRefusal(s.pendingBackgroundLocked(), action)
}

// pendingBackground returns the sub-agent supervisor pending checks consult: the
// live delegation epoch of an interactive session, so the check follows an
// accepted clear instead of the process's startup supervisor.
func (s *Session) pendingBackground() agent.BackgroundAgents {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.pendingBackgroundLocked()
}

// pendingBackgroundLocked is pendingBackground for callers that hold s.mu.
func (s *Session) pendingBackgroundLocked() agent.BackgroundAgents {
	if sup := s.delegation.supervisor(); sup != nil {
		return sup
	}
	return s.deps.Background
}

func pendingRefusal(bg agent.BackgroundAgents, action string) error {
	if bg == nil {
		return nil
	}
	pending := bg.Pending()
	if len(pending) == 0 {
		return nil
	}
	msg := fmt.Sprintf("%d sub-agents still running; wait for them or stop them first", len(pending))
	return fmt.Errorf("%s: %s", action, msg)
}

func (s *Session) refuseWhilePending(action string) error {
	err := pendingRefusal(s.pendingBackground(), action)
	if err != nil {
		s.events.Emit(output.NewOverlayReportEvent("Context Report", err.Error()))
	}
	return err
}

func (s *Session) reportLoadGuardError(err error) error {
	if errors.Is(err, errRunInProgress) {
		return s.refuseRunInProgress("load session")
	}
	s.events.Emit(output.NewOverlayReportEvent("Context Report", err.Error()))
	return err
}
