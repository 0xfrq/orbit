package worker

import (
	"context"
	"errors"

	"github.com/google/uuid"

	"github.com/orbit-platform/orbit/internal/deployments"
)

// HandleCancelled reacts to orbit.deployments.cancelled. It settles a queued
// or in-flight deployment as CANCELLED when the state machine allows it; a
// worker running the pipeline observes the cancel flag and stops at its next
// checkpoint. Terminal deployments are untouched.
func (s *Service) HandleCancelled(ctx context.Context, depID uuid.UUID) error {
	dep, err := s.svc.GetRecord(ctx, depID)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return nil
	}
	if dep.Status.Settled() {
		return nil
	}
	if dep.Status == deployments.StatusCancelling {
		_, err = s.svc.FinalizeCancel(ctx, depID, s.worker)
		return err
	}
	if deployments.CanTransition(dep.Status, deployments.StatusCancelling) {
		ok, err := s.svc.Transition(ctx, depID, dep.Status, deployments.StatusCancelling, "cancellation requested", s.worker)
		if err != nil {
			return err
		}
		if ok {
			_, err = s.svc.FinalizeCancel(ctx, depID, s.worker)
			return err
		}
		return nil
	}
	// Some mid-pipeline states only allow CANCELLING via the worker; leave
	// them for the running worker, which checks cancel_requested_at.
	return nil
}
