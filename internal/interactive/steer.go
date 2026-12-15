package interactive

import (
	"context"
	"errors"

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

// errNoActiveRun is returned when a steer arrives with no run or active oneshot
// phase able to receive it.
var errNoActiveRun = errors.New("no active run or phase to receive a steer")

// Steer queues a steer message on the session's steering queue, wakes the
// driver or active phase to deliver it, and records it in prompt history. It
// returns an error before enqueueing when no run or active phase can receive a
// steer. Errors after enqueueing are returned without removing the queued
// message.
func (s *Session) Steer(ctx context.Context, in SteerInput) error {
	if !s.canReceiveSteer() {
		return errNoActiveRun
	}
	s.runController.SteerQueue().Add(agent.SteerMessage{ID: in.ID, Text: in.Text, Images: in.Images})
	var errs []error
	if err := s.Handle(ctx, NotifySteer{}); err != nil {
		errs = append(errs, err)
	}
	if err := s.Handle(ctx, RecordPromptHistory{Text: in.Text}); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// WithdrawSubmission removes a buffered prompt or correlated steer with the
// given non-empty submission ID from the active conversation driver before it
// is consumed. It reports whether an item was removed.
func (s *Session) WithdrawSubmission(id string) bool {
	if id == "" {
		return false
	}
	s.mu.RLock()
	h := s.driver
	s.mu.RUnlock()
	if h == nil || h.drv == nil {
		return false
	}
	return h.drv.WithdrawSubmission(id)
}

// canReceiveSteer reports whether a run or active oneshot phase can receive a
// steer. An active phase owns the shared queue for the whole oneshot run,
// including between phases.
func (s *Session) canReceiveSteer() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.phase != nil || s.runActiveLocked()
}
