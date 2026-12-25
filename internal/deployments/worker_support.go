package deployments

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/orbit-platform/orbit/internal/audit"
	"github.com/orbit-platform/orbit/internal/events"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/database"
)

// FinalizeCancel moves CANCELLING to CANCELLED and records the audit/outbox
// evidence. It is safe to call repeatedly.
func (s *Service) FinalizeCancel(ctx context.Context, depID uuid.UUID, workerID string) (bool, error) {
	ok := false
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var status Status
		var kind string
		var release int64
		var appID, envID, orgID uuid.UUID
		err := tx.QueryRow(ctx, "SELECT d.status, d.kind, d.release_number, d.application_id, d.environment_id, p.organization_id FROM deployments d JOIN projects p ON p.id = d.project_id WHERE d.id = $1 FOR UPDATE OF d", depID).
			Scan(&status, &kind, &release, &appID, &envID, &orgID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("deployment")
		}
		if err != nil {
			return err
		}
		if status.Settled() {
			return nil
		}
		if status != StatusCancelling {
			if !CanTransition(status, StatusCancelling) {
				return nil
			}
			if _, err := tx.Exec(ctx, "UPDATE deployments SET status = 'CANCELLING', status_reason = $2, updated_at = now() WHERE id = $1 AND status = $3", depID, "cancellation requested", status); err != nil {
				return err
			}
			status = StatusCancelling
		}
		if _, err := tx.Exec(ctx, "UPDATE deployments SET status = 'CANCELLED', status_reason = $2, completed_at = now(), updated_at = now() WHERE id = $1 AND status = 'CANCELLING'", depID, "cancelled"); err != nil {
			return err
		}
		if err := insertEvent(ctx, tx, depID, "deployment.cancelled", "deployment cancelled before completion", map[string]any{"worker_id": workerID}); err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, audit.Entry{OrganizationID: orgID, Action: "deployment.cancelled", ResourceType: "deployment", ResourceID: &depID, Metadata: map[string]any{"kind": kind, "worker_id": workerID}}); err != nil {
			return err
		}
		ok = true
		return nil
	})
	if err != nil {
		if _, ok := apperr.As(err); ok {
			return false, err
		}
		return false, apperr.Internal(err)
	}
	return ok, nil
}

type RuntimeSnapshot struct {
	ProjectID           uuid.UUID       "json:\"project_id\""
	ApplicationID       uuid.UUID       "json:\"application_id\""
	EnvironmentID       uuid.UUID       "json:\"environment_id\""
	CurrentDeploymentID *uuid.UUID      "json:\"current_deployment_id\""
	DesiredReplicas     int             "json:\"desired_replicas\""
	RuntimeStatus       json.RawMessage "json:\"runtime_status\""
	RuntimeUpdatedAt    *time.Time      "json:\"runtime_updated_at\""
}

func (s *Service) GetRuntimeSnapshot(ctx context.Context, appID, envID uuid.UUID) (*RuntimeSnapshot, error) {
	var r RuntimeSnapshot
	var raw []byte
	err := s.pool.QueryRow(ctx, "SELECT project_id, application_id, environment_id, current_deployment_id, desired_replicas, runtime_status, runtime_updated_at FROM application_runtimes WHERE application_id = $1 AND environment_id = $2", appID, envID).
		Scan(&r.ProjectID, &r.ApplicationID, &r.EnvironmentID, &r.CurrentDeploymentID, &r.DesiredReplicas, &raw, &r.RuntimeUpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Internal(err)
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	r.RuntimeStatus = raw
	return &r, nil
}

// ListRunningRuntimeDeployments returns the current RUNNING deployment per
// application/environment for the reconciler.
type RunningRuntime struct {
	ApplicationID   uuid.UUID
	EnvironmentID   uuid.UUID
	ProjectID       uuid.UUID
	OrganizationID  uuid.UUID
	ApplicationSlug string
	EnvironmentSlug string
	DeploymentID    uuid.UUID
	DesiredReplicas int
}

func (s *Service) ListRunningRuntimes(ctx context.Context, limit int) ([]RunningRuntime, error) {
	if limit <= 0 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx, "SELECT r.application_id, r.environment_id, r.project_id, p.organization_id, a.slug, e.slug, r.current_deployment_id, r.desired_replicas FROM application_runtimes r JOIN applications a ON a.id = r.application_id JOIN projects p ON p.id = r.project_id JOIN environments e ON e.id = r.environment_id WHERE r.current_deployment_id IS NOT NULL ORDER BY r.updated_at LIMIT $1", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RunningRuntime
	for rows.Next() {
		var r RunningRuntime
		if err := rows.Scan(&r.ApplicationID, &r.EnvironmentID, &r.ProjectID, &r.OrganizationID, &r.ApplicationSlug, &r.EnvironmentSlug, &r.DeploymentID, &r.DesiredReplicas); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Service) RecordRuntimeSample(ctx context.Context, appID, depID uuid.UUID, cpu int64, memory int64, ready, desired int) error {
	_, err := s.pool.Exec(ctx, "INSERT INTO runtime_samples (application_id, deployment_id, cpu_millicores, memory_bytes, ready_replicas, desired_replicas) VALUES ($1, $2, $3, $4, $5, $6)", appID, depID, cpu, memory, ready, desired)
	return err
}

func (s *Service) DesiredReplicasOf(ctx context.Context, appID, envID uuid.UUID) (int, error) {
	var n int
	err := s.pool.QueryRow(ctx, "SELECT desired_replicas FROM application_runtimes WHERE application_id = $1 AND environment_id = $2", appID, envID).Scan(&n)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

// SetDesiredReplicas updates the desired replica count for a runtime.
func (s *Service) SetDesiredReplicas(ctx context.Context, appID, envID uuid.UUID, replicas int) error {
	_, err := s.pool.Exec(ctx, "UPDATE application_runtimes SET desired_replicas = $3, updated_at = now() WHERE application_id = $1 AND environment_id = $2", appID, envID, replicas)
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// DeploymentTarget carries IDs and slugs needed by the runtime agent.
type DeploymentTarget struct {
	OrganizationID  uuid.UUID
	ProjectID       uuid.UUID
	ApplicationID   uuid.UUID
	EnvironmentID   uuid.UUID
	ApplicationSlug string
	EnvironmentSlug string
}

func (s *Service) DeploymentTarget(ctx context.Context, depID uuid.UUID) (DeploymentTarget, error) {
	var t DeploymentTarget
	err := s.pool.QueryRow(ctx, "SELECT p.organization_id, d.project_id, d.application_id, d.environment_id, a.slug, e.slug FROM deployments d JOIN applications a ON a.id = d.application_id JOIN projects p ON p.id = d.project_id JOIN environments e ON e.id = d.environment_id WHERE d.id = $1", depID).
		Scan(&t.OrganizationID, &t.ProjectID, &t.ApplicationID, &t.EnvironmentID, &t.ApplicationSlug, &t.EnvironmentSlug)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, apperr.NotFound("deployment")
	}
	if err != nil {
		return t, apperr.Internal(err)
	}
	return t, nil
}

// StaleDeploymentRow is the reconciler view of a non-settled deployment.
type StaleDeploymentRow struct {
	ID              uuid.UUID
	Status          Status
	Kind            string
	CancelRequested bool
	LastHeartbeatAt *time.Time
	UpdatedAt       time.Time
	CreatedAt       time.Time
}

func (s *Service) ListStaleDeployments(ctx context.Context, staleAfter time.Duration) ([]StaleDeploymentRow, error) {
	rows, err := s.pool.Query(ctx, "SELECT id, status, kind, cancel_requested_at IS NOT NULL, last_heartbeat_at, updated_at, created_at FROM deployments WHERE status NOT IN ('RUNNING','FAILED','CANCELLED','ROLLED_BACK') AND COALESCE(last_heartbeat_at, updated_at, created_at) < now() - $1::interval ORDER BY created_at LIMIT 200", staleAfter.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []StaleDeploymentRow
	for rows.Next() {
		var r StaleDeploymentRow
		var status string
		if err := rows.Scan(&r.ID, &status, &r.Kind, &r.CancelRequested, &r.LastHeartbeatAt, &r.UpdatedAt, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Status = Status(status)
		out = append(out, r)
	}
	return out, rows.Err()
}

// FinalizeStaleCancels settles CANCELLING deployments whose worker has gone
// away (no heartbeat within staleAfter).
func (s *Service) ListStaleCancelling(ctx context.Context, staleAfter time.Duration) ([]uuid.UUID, error) {
	rows, err := s.pool.Query(ctx, "SELECT id FROM deployments WHERE status = 'CANCELLING' AND COALESCE(last_heartbeat_at, updated_at, created_at) < now() - $1::interval LIMIT 200", staleAfter.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []uuid.UUID
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// RuntimeStatusFromAgent persists an observed runtime status snapshot on
// application_runtimes (without touching deployment status).
func (s *Service) SetRuntimeObserved(ctx context.Context, appID, envID uuid.UUID, status json.RawMessage, currentDep *uuid.UUID) error {
	_, err := s.pool.Exec(ctx, "UPDATE application_runtimes SET runtime_status = $3, runtime_updated_at = now(), updated_at = now() WHERE application_id = $1 AND environment_id = $2", appID, envID, nonNilJSON(status))
	if err != nil {
		return apperr.Internal(err)
	}
	_ = currentDep
	return nil
}

var _ = events.TypeDeploymentCancelled
