package interactive

import (
	"context"
	"errors"
	"strings"

	"github.com/luispabon/steiner/internal/agent"
)

// SteerInput is a user steer message submitted while a run or active oneshot
// phase can receive it. ID optionally correlates the steer with a host
// submission.
type SteerInput struct {
	ID     string
	Text   string
	Images []agent.ImageBlock
}

var (
	// ErrNoActiveRun is returned by Session.Steer before enqueueing when no run
	// or active oneshot phase can receive a steer.
	ErrNoActiveRun = errors.New("no active run or phase to receive a steer")
	// ErrBlankSteer is returned by Session.Steer before enqueueing when a
	// correlated steer has blank text and no images.
	ErrBlankSteer = errors.New("blank steer text with no images")
)

// SteerQueuedError reports that Session.Steer queued the steer and a step after
// enqueueing then failed. Callers must treat the steer as accepted: it remains
// queued. Err holds the joined failures and is unwrapped for errors.Is and
// errors.As.
type SteerQueuedError struct {
	Err error
}

// Error returns the joined post-enqueue failures.
func (e *SteerQueuedError) Error() string {
	if e == nil || e.Err == nil {
		return "steer queued"
	}
	return e.Err.Error()
}

// Unwrap returns the joined post-enqueue failures.
func (e *SteerQueuedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Steer queues a steer message on the session's steering queue, wakes the
// driver or active phase to deliver it, and records it in prompt history. It
// returns ErrNoActiveRun or ErrBlankSteer before enqueueing. A post-enqueue
// failure returns *SteerQueuedError without removing the queued message.
func (s *Session) Steer(ctx context.Context, in SteerInput) error {
	if !s.canReceiveSteer() {
		return ErrNoActiveRun
	}
	if in.ID != "" && strings.TrimSpace(in.Text) == "" && len(in.Images) == 0 {
		return ErrBlankSteer
	}
	s.runController.SteerQueue().Add(agent.SteerMessage{ID: in.ID, Text: in.Text, Images: in.Images})
	var errs []error
	if err := s.Handle(ctx, NotifySteer{}); err != nil {
		errs = append(errs, err)
	}
	if err := s.Handle(ctx, RecordPromptHistory{Text: in.Text}); err != nil {
		errs = append(errs, err)
	}
	return steerQueuedError(errs)
}

// steerQueuedError classifies post-enqueue failures as an accepted steer with
// warnings, and reports nil when none failed.
func steerQueuedError(errs []error) error {
	if err := errors.Join(errs...); err != nil {
		return &SteerQueuedError{Err: err}
	}
	return nil
}

// WithdrawSubmission removes a buffered prompt or correlated steer with the
// given non-empty submission ID before it is consumed. It asks the active
// conversation driver first, then removes the steer from the shared steer queue
// while an active oneshot phase owns it. It reports whether an item was removed.
func (s *Session) WithdrawSubmission(id string) bool {
	if id == "" {
		return false
	}
	s.mu.RLock()
	h := s.driver
	phaseOwned := s.phase != nil
	s.mu.RUnlock()
	if h != nil && h.drv != nil && h.drv.WithdrawSubmission(id) {
		return true
	}
	if !phaseOwned || s.runController == nil {
		return false
	}
	return s.runController.SteerQueue().RemoveByID(id)
}

// canReceiveSteer reports whether a run or active oneshot phase can receive a
// steer. An active phase owns the shared queue for the whole oneshot run,
// including between phases.
func (s *Session) canReceiveSteer() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.phase != nil || s.runActiveLocked()
}
