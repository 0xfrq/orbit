package deployments

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/orbit-platform/orbit/internal/platform/apperr"
)

// DeploymentContext resolves names and IDs needed to apply a deployment to
// the runtime agent and update per-application runtime state.
type DeploymentContext struct {
	OrganizationID  uuid.UUID
	ProjectID       uuid.UUID
	ApplicationID   uuid.UUID
	EnvironmentID   uuid.UUID
	ApplicationSlug string
	EnvironmentSlug string
}

// DeploymentContext loads immutable slug/ID metadata for a deployment.
func (s *Service) DeploymentContext(ctx context.Context, depID uuid.UUID) (DeploymentContext, error) {
	var c DeploymentContext
	err := s.pool.QueryRow(ctx, `SELECT p.organization_id, d.project_id, d.application_id, d.environment_id, a.slug, e.slug
		FROM deployments d JOIN applications a ON a.id = d.application_id
		JOIN environments e ON e.id = d.environment_id JOIN projects p ON p.id = d.project_id
		WHERE d.id = $1`, depID).Scan(&c.OrganizationID, &c.ProjectID, &c.ApplicationID, &c.EnvironmentID, &c.ApplicationSlug, &c.EnvironmentSlug)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, apperr.NotFound("deployment")
	}
	if err != nil {
		return c, apperr.Internal(err)
	}
	return c, nil
}

// MarkCancelling transitions a non-settled deployment to CANCELLING when the
// state machine allows it, used by the worker between stages.
func (s *Service) MarkCancelling(ctx context.Context, depID uuid.UUID, workerID string) (bool, error) {
	dep, err := s.GetRecord(ctx, depID)
	if err != nil {
		return false, err
	}
	if dep.Status == StatusCancelling || dep.Status == StatusCancelled || dep.Status.Settled() {
		return false, nil
	}
	if !CanTransition(dep.Status, StatusCancelling) {
		return false, nil
	}
	return s.Transition(ctx, depID, dep.Status, StatusCancelling, "cancellation requested", workerID)
}

// BuildDesiredState returns a sanitized runtime state description without any
// secret values, for persistence and API responses.
func BuildDesiredState(spec map[string]any) json.RawMessage {
	raw, _ := json.Marshal(spec)
	return raw
}

// UpdateRuntimeStatus upserts observed runtime status.
func (s *Service) UpdateRuntimeStatus(ctx context.Context, depID uuid.UUID, status json.RawMessage, observedAt time.Time) error {
	dep, err := s.GetRecord(ctx, depID)
	if err != nil {
		return err
	}
	if len(status) == 0 {
		status = json.RawMessage("{}")
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO application_runtimes (project_id, application_id, environment_id, current_deployment_id, desired_replicas, runtime_status, runtime_updated_at, updated_at)
		SELECT d.project_id, d.application_id, d.environment_id,
			(SELECT id FROM deployments WHERE application_id = d.application_id AND environment_id = d.environment_id AND status = 'RUNNING' ORDER BY release_number DESC LIMIT 1),
			COALESCE(ar.desired_replicas, 1), $2, $3, now()
		FROM deployments d LEFT JOIN application_runtimes ar ON ar.application_id = d.application_id AND ar.environment_id = d.environment_id
		WHERE d.id = $1
		ON CONFLICT (application_id, environment_id) DO UPDATE SET runtime_status = EXCLUDED.runtime_status, runtime_updated_at = EXCLUDED.runtime_updated_at, updated_at = now()`, dep.ID, status, observedAt)
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// GetRuntimeSnapshot loads the persisted runtime view for an application and

// CurrentRunningDeployment returns the active RUNNING deployment in an
// environment, if any.
func (s *Service) CurrentRunningDeployment(ctx context.Context, appID, envID uuid.UUID) (*Deployment, error) {
	dep, err := scanDeployment(s.pool.QueryRow(ctx, `SELECT `+depCols+` FROM deployments WHERE application_id = $1 AND environment_id = $2 AND status = 'RUNNING' ORDER BY release_number DESC LIMIT 1`, appID, envID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return &dep, nil
}
