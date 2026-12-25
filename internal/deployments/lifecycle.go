package deployments

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/orbit-platform/orbit/internal/audit"
	"github.com/orbit-platform/orbit/internal/events"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/database"
	"github.com/orbit-platform/orbit/internal/platform/nats"
)

// ErrStateChanged is returned by worker-only record methods when a concurrent
// transition (cancellation, another worker) moved the deployment first. The
// worker treats it as a signal to stop and inspect the new state.
var ErrStateChanged = errors.New("deployment state changed concurrently")

// Transition performs a conditional state change for intermediate states. It
// validates the transition against the state machine and only succeeds when
// the row is still in the expected "from" state, serializing concurrent
// transitions. Terminal states RUNNING/FAILED/CANCELLED must use the dedicated
// completion methods below.
func (s *Service) Transition(ctx context.Context, depID uuid.UUID, from, to Status, reason, workerID string) (bool, error) {
	if err := CheckTransition(from, to); err != nil {
		return false, err
	}
	if to == StatusRunning || to == StatusFailed || to == StatusCancelled {
		return false, errors.New("terminal transitions must use CompleteSuccess, CompleteFailure or FinalizeCancel")
	}
	if len(reason) > 500 {
		reason = reason[:500]
	}
	ok := false
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE deployments SET status = $3, status_reason = $4, updated_at = now(),
			started_at = CASE WHEN $3 <> 'QUEUED' THEN COALESCE(started_at, now()) ELSE started_at END,
			last_heartbeat_at = now(),
			worker_id = CASE WHEN $5 <> '' THEN $5 ELSE worker_id END
			WHERE id = $1 AND status = $2`, depID, from, to, reason, workerID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		ok = true
		return insertEvent(ctx, tx, depID, "status.changed", statusMessage(reason, from, to), map[string]any{"from": from, "to": to})
	})
	if err != nil {
		return false, apperr.Internal(err)
	}
	return ok, nil
}

func statusMessage(reason string, from, to Status) string {
	if reason != "" {
		return reason
	}
	return "status changed from " + string(from) + " to " + string(to)
}

// StartAttempt records a new worker processing attempt and marks the worker as
// owner of the deployment heartbeat.
func (s *Service) StartAttempt(ctx context.Context, depID uuid.UUID, workerID string) (int, error) {
	var attempt int
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `INSERT INTO deployment_attempts (deployment_id, attempt_number, worker_identifier, status)
			SELECT $1, COALESCE(MAX(attempt_number), 0) + 1, $2, 'STARTED' FROM deployment_attempts WHERE deployment_id = $1
			RETURNING attempt_number`, depID, workerID).Scan(&attempt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE deployments SET worker_id = $2, last_heartbeat_at = now(), updated_at = now()
			WHERE id = $1 AND status NOT IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK')`, depID, workerID)
		return err
	})
	if err != nil {
		return 0, apperr.Internal(err)
	}
	return attempt, nil
}

// FinishAttempt closes one processing attempt with its outcome.
func (s *Service) FinishAttempt(ctx context.Context, depID uuid.UUID, attempt int, workerID, status, errorCode, errorMessage string) error {
	if len(errorMessage) > 500 {
		errorMessage = errorMessage[:500]
	}
	_, err := s.pool.Exec(ctx, `UPDATE deployment_attempts SET status = $3, completed_at = now(), error_code = $4, error_message = $5
		WHERE deployment_id = $1 AND attempt_number = $2`, depID, attempt, status, errorCode, errorMessage)
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// Heartbeat extends the worker liveness timestamp while a stage is running.
func (s *Service) Heartbeat(ctx context.Context, depID uuid.UUID, workerID string) error {
	_, err := s.pool.Exec(ctx, `UPDATE deployments SET last_heartbeat_at = now()
		WHERE id = $1 AND worker_id = $2 AND status NOT IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK')`, depID, workerID)
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// CancelRequested reports whether cancellation was requested for the deployment.
func (s *Service) CancelRequested(ctx context.Context, depID uuid.UUID) (bool, error) {
	var requested bool
	err := s.pool.QueryRow(ctx, `SELECT cancel_requested_at IS NOT NULL FROM deployments WHERE id = $1`, depID).Scan(&requested)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, apperr.NotFound("deployment")
	}
	if err != nil {
		return false, apperr.Internal(err)
	}
	return requested, nil
}

// RecordSourceResolution stores the immutable commit SHA resolved for a
// deployment (from an explicit commit or a branch lookup).
func (s *Service) RecordSourceResolution(ctx context.Context, depID uuid.UUID, commitSHA, branch, message string) error {
	if len(message) > 500 {
		message = message[:500]
	}
	return database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE deployments SET commit_sha = $2,
			branch = COALESCE(NULLIF($3, ''), branch), commit_message = $4, updated_at = now()
			WHERE id = $1 AND status = 'FETCHING_SOURCE'`, depID, commitSHA, branch, message)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStateChanged
		}
		return insertEvent(ctx, tx, depID, "source.resolved", "commit pinned to "+commitSHA, map[string]any{"commit_sha": commitSHA, "branch": branch})
	})
}

// RecordImage stores the pushed immutable image repository and digest.
func (s *Service) RecordImage(ctx context.Context, depID uuid.UUID, imageRef, imageDigest string) error {
	return database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE deployments SET image_ref = $2, image_digest = $3, updated_at = now()
			WHERE id = $1 AND status = 'PUSHING_IMAGE'`, depID, imageRef, imageDigest)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStateChanged
		}
		return insertEvent(ctx, tx, depID, "image.pushed", "image pushed to registry", map[string]any{"image_ref": imageRef, "image_digest": imageDigest})
	})
}

// RecordDesiredState persists the desired runtime state sent to the runtime
// agent (no secret values) and optionally the generated ingress URL.
func (s *Service) RecordDesiredState(ctx context.Context, depID uuid.UUID, desired json.RawMessage, ingressURL string) error {
	return database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE deployments SET desired_state = $2, ingress_url = CASE WHEN $3 <> '' THEN $3 ELSE ingress_url END, updated_at = now()
			WHERE id = $1 AND status NOT IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK')`, depID, nonNilJSON(desired), ingressURL)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrStateChanged
		}
		return insertEvent(ctx, tx, depID, "runtime.applied", "runtime resources applied; awaiting readiness", nil)
	})
}

// RecordObserved stores the latest observed runtime rollout state while waiting
// for readiness and refreshes the worker heartbeat.
func (s *Service) RecordObserved(ctx context.Context, depID uuid.UUID, observed json.RawMessage, message string) error {
	if len(message) > 500 {
		message = message[:500]
	}
	tag, err := s.pool.Exec(ctx, `UPDATE deployments SET observed_state = $2, status_reason = $3, last_heartbeat_at = now(), updated_at = now()
		WHERE id = $1 AND status = 'WAITING_FOR_READINESS'`, depID, nonNilJSON(observed), message)
	if err != nil {
		return apperr.Internal(err)
	}
	if tag.RowsAffected() == 0 {
		return ErrStateChanged
	}
	return nil
}

// CompleteSuccess promotes a deployment from WAITING_FOR_READINESS to RUNNING
// after readiness has been observed. In one transaction it updates the
// per-environment current release, runtime status and desired replicas, marks
// the superseded release ROLLED_BACK for successful rollbacks, appends events,
// and enqueues the deployment.completed outbox event.
func (s *Service) CompleteSuccess(ctx context.Context, depID uuid.UUID, workerID string, observed json.RawMessage, ingressURL string) (bool, error) {
	ok := false
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var (
			status                  Status
			kind                    string
			projectID, appID, envID uuid.UUID
			orgID                   uuid.UUID
			supersedes              *uuid.UUID
			release                 int64
			runtimeRaw              []byte
			cancelRequested         bool
		)
		err := tx.QueryRow(ctx, `SELECT d.status, d.kind, d.project_id, d.application_id, d.environment_id, p.organization_id,
			d.supersedes_id, d.release_number, d.runtime_configuration, d.cancel_requested_at IS NOT NULL
			FROM deployments d JOIN applications a ON a.id = d.application_id JOIN projects p ON p.id = a.project_id
			WHERE d.id = $1 FOR UPDATE OF d`, depID).
			Scan(&status, &kind, &projectID, &appID, &envID, &orgID, &supersedes, &release, &runtimeRaw, &cancelRequested)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("deployment")
		}
		if err != nil {
			return err
		}
		if cancelRequested {
			return ErrStateChanged
		}
		if status != StatusWaitingForReadiness {
			return nil
		}
		if !CanTransition(status, StatusRunning) {
			return &ErrInvalidTransition{From: status, To: StatusRunning}
		}
		desiredReplicas := 1
		var rc struct {
			Replicas int `json:"replicas"`
		}
		if json.Unmarshal(runtimeRaw, &rc) == nil && rc.Replicas >= 0 {
			desiredReplicas = rc.Replicas
		}
		now := time.Now().UTC()
		if _, err := tx.Exec(ctx, `UPDATE deployments SET status = 'RUNNING', status_reason = '', observed_state = $2,
			ingress_url = CASE WHEN $3 <> '' THEN $3 ELSE ingress_url END, completed_at = $4, updated_at = $4, last_heartbeat_at = $4
			WHERE id = $1`, depID, nonNilJSON(observed), ingressURL, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO application_runtimes (project_id, application_id, environment_id, current_deployment_id, desired_replicas, runtime_status, runtime_updated_at, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $7)
			ON CONFLICT (application_id, environment_id) DO UPDATE SET
				current_deployment_id = EXCLUDED.current_deployment_id,
				desired_replicas = EXCLUDED.desired_replicas,
				runtime_status = EXCLUDED.runtime_status,
				runtime_updated_at = EXCLUDED.runtime_updated_at,
				updated_at = EXCLUDED.updated_at`,
			projectID, appID, envID, depID, desiredReplicas, nonNilJSON(observed), now); err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, depID, "status.changed", "deployment is running and ready", map[string]any{"from": StatusWaitingForReadiness, "to": StatusRunning}); err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, depID, "deployment.completed", "deployment reached RUNNING", map[string]any{"release_number": release, "kind": kind, "worker_id": workerID}); err != nil {
			return err
		}
		if kind == "rollback" && supersedes != nil {
			tag, err := tx.Exec(ctx, `UPDATE deployments SET status = 'ROLLED_BACK', status_reason = $2, updated_at = now()
				WHERE id = $1 AND status = 'RUNNING'`, *supersedes, "superseded by rollback deployment "+depID.String())
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				if err := insertEvent(ctx, tx, *supersedes, "status.changed", "release superseded by successful rollback", map[string]any{"from": StatusRunning, "to": StatusRolledBack, "rollback_deployment_id": depID}); err != nil {
					return err
				}
			}
		}
		if err := audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, Action: "deployment.completed", ResourceType: "deployment", ResourceID: &depID,
			Metadata: map[string]any{"release_number": release, "kind": kind, "worker_id": workerID},
		}); err != nil {
			return err
		}
		payload := nats.DeploymentEventPayload{DeploymentID: depID.String(), ApplicationID: appID.String(), EnvironmentID: envID.String(), Kind: kind, ReleaseNumber: release, Status: string(StatusRunning)}
		if _, err := events.Enqueue(ctx, tx, "deployment", depID, events.TypeDeploymentCompleted, payload); err != nil {
			return err
		}
		ok = true
		return nil
	})
	if errors.Is(err, ErrStateChanged) {
		return false, nil
	}
	if err != nil {
		if _, isApp := apperr.As(err); isApp {
			return false, err
		}
		return false, apperr.Internal(err)
	}
	return ok, nil
}

// CompleteFailure marks any non-settled deployment FAILED, records an event,
// writes an audit row and enqueues deployment.failed in the same transaction.
func (s *Service) CompleteFailure(ctx context.Context, depID uuid.UUID, workerID, errorCode, reason string) (bool, error) {
	if len(reason) > 500 {
		reason = reason[:500]
	}
	if len(errorCode) > 64 {
		errorCode = errorCode[:64]
	}
	ok := false
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var status Status
		var orgID, appID, envID uuid.UUID
		var kind string
		var release int64
		err := tx.QueryRow(ctx, `SELECT d.status, d.kind, d.release_number, d.application_id, d.environment_id, p.organization_id
			FROM deployments d JOIN applications a ON a.id = d.application_id JOIN projects p ON p.id = a.project_id
			WHERE d.id = $1 FOR UPDATE OF d`, depID).Scan(&status, &kind, &release, &appID, &envID, &orgID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("deployment")
		}
		if err != nil {
			return err
		}
		if status.Settled() {
			return nil
		}
		if !CanTransition(status, StatusFailed) {
			return &ErrInvalidTransition{From: status, To: StatusFailed}
		}
		if _, err := tx.Exec(ctx, `UPDATE deployments SET status = 'FAILED', status_reason = $2, completed_at = now(), updated_at = now()
			WHERE id = $1`, depID, reason); err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, depID, "status.changed", "deployment failed: "+reason, map[string]any{"from": status, "to": StatusFailed, "error_code": errorCode}); err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, depID, "deployment.failed", reason, map[string]any{"error_code": errorCode, "worker_id": workerID}); err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, Action: "deployment.failed", ResourceType: "deployment", ResourceID: &depID,
			Metadata: map[string]any{"error_code": errorCode, "reason": reason, "from_status": status},
		}); err != nil {
			return err
		}
		payload := nats.DeploymentEventPayload{DeploymentID: depID.String(), ApplicationID: appID.String(), EnvironmentID: envID.String(), Kind: kind, ReleaseNumber: release, Status: string(StatusFailed), Reason: reason}
		if _, err := events.Enqueue(ctx, tx, "deployment", depID, events.TypeDeploymentFailed, payload); err != nil {
			return err
		}
		ok = true
		return nil
	})
	if err != nil {
		if _, isApp := apperr.As(err); isApp {
			return false, err
		}
		return false, apperr.Internal(err)
	}
	return ok, nil
}

// AppendLog appends one bounded log line to a deployment stream.
func (s *Service) AppendLog(ctx context.Context, depID uuid.UUID, stream, message string) error {
	switch stream {
	case "build", "deploy", "system":
	default:
		stream = "system"
	}
	message = strings.ReplaceAll(message, string(rune(0)), "")
	if len(message) > 4000 {
		message = message[:4000]
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO deployment_logs (deployment_id, stream, message) VALUES ($1, $2, $3)`, depID, stream, message)
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// AppendEvent writes a standalone deployment event (for example a scale or
// runtime observation) without changing deployment state.
func (s *Service) AppendEvent(ctx context.Context, depID uuid.UUID, eventType, message string, metadata map[string]any) error {
	return database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		return insertEvent(ctx, tx, depID, eventType, message, metadata)
	})
}

// LastHeartbeatAge returns how long ago a deployment's worker last heartbeat.
func (s *Service) LastHeartbeatAge(ctx context.Context, depID uuid.UUID) (time.Duration, error) {
	var age *time.Duration
	err := s.pool.QueryRow(ctx, `SELECT extract(epoch FROM (now() - last_heartbeat_at)) * interval '1 second' FROM deployments WHERE id = $1`, depID).Scan(&age)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, apperr.NotFound("deployment")
	}
	if err != nil || age == nil {
		return 0, err
	}
	return *age, nil
}
