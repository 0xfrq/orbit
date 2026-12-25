// Package deployments owns deployment records, their explicit state machine,
// the transactional outbox hand-off, and the durable transition methods used
// by the worker and reconciler.
package deployments

import "fmt"

type Status string

const (
	StatusQueued              Status = "QUEUED"
	StatusFetchingSource      Status = "FETCHING_SOURCE"
	StatusBuilding            Status = "BUILDING"
	StatusPushingImage        Status = "PUSHING_IMAGE"
	StatusDeploying           Status = "DEPLOYING"
	StatusWaitingForReadiness Status = "WAITING_FOR_READINESS"
	StatusRunning             Status = "RUNNING"
	StatusFailed              Status = "FAILED"
	StatusCancelling          Status = "CANCELLING"
	StatusCancelled           Status = "CANCELLED"
	StatusRollingBack         Status = "ROLLING_BACK"
	StatusRolledBack          Status = "ROLLED_BACK"
)

func (s Status) Valid() bool {
	switch s {
	case StatusQueued, StatusFetchingSource, StatusBuilding, StatusPushingImage, StatusDeploying,
		StatusWaitingForReadiness, StatusRunning, StatusFailed, StatusCancelling, StatusCancelled,
		StatusRollingBack, StatusRolledBack:
		return true
	}
	return false
}

// Settled reports whether the pipeline for this deployment has stopped. RUNNING
// is settled but a later rollback may still supersede it (RUNNING -> ROLLED_BACK).
func (s Status) Settled() bool {
	switch s {
	case StatusRunning, StatusFailed, StatusCancelled, StatusRolledBack:
		return true
	}
	return false
}

// Transitions is the complete allow-list of legal state changes. Terminal
// states FAILED, CANCELLED and ROLLED_BACK have no outgoing transitions.
var Transitions = map[Status][]Status{
	StatusQueued:              {StatusFetchingSource, StatusRollingBack, StatusDeploying, StatusCancelling, StatusFailed},
	StatusFetchingSource:      {StatusBuilding, StatusCancelling, StatusFailed},
	StatusBuilding:            {StatusPushingImage, StatusCancelling, StatusFailed},
	StatusPushingImage:        {StatusDeploying, StatusCancelling, StatusFailed},
	StatusDeploying:           {StatusWaitingForReadiness, StatusCancelling, StatusFailed},
	StatusRollingBack:         {StatusWaitingForReadiness, StatusCancelling, StatusFailed},
	StatusWaitingForReadiness: {StatusRunning, StatusCancelling, StatusFailed},
	StatusCancelling:          {StatusCancelled, StatusFailed},
	StatusRunning:             {StatusRolledBack},
	StatusFailed:              {},
	StatusCancelled:           {},
	StatusRolledBack:          {},
}

// CanTransition reports whether from -> to is legal.
func CanTransition(from, to Status) bool {
	for _, candidate := range Transitions[from] {
		if candidate == to {
			return true
		}
	}
	return false
}

// CheckTransition validates and returns a descriptive error for illegal moves.
func CheckTransition(from, to Status) error {
	if !from.Valid() || !to.Valid() || !CanTransition(from, to) {
		return fmt.Errorf("illegal deployment transition %s -> %s", from, to)
	}
	return nil
}

// ExpectedInitialStage returns the first pipeline state after QUEUED for a
// deployment kind: deploy fetches source, rollback rolls back the runtime, and
// restart re-applies the current revision.
func ExpectedInitialStage(kind string) Status {
	switch kind {
	case "rollback":
		return StatusRollingBack
	case "restart":
		return StatusDeploying
	default:
		return StatusFetchingSource
	}
}
