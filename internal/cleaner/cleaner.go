// Package cleaner adapts the runtime agent to the application/project
// cleanup hooks so deleting an application removes its Kubernetes workloads.
package cleaner

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/agent"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
)

// Agent is the runtime deletion surface.
type Agent interface {
	DeleteApplication(ctx context.Context, app agent.ApplicationRef) error
}

// Cleaner resolves ownership metadata and deletes runtime resources.
type Cleaner struct {
	pool   *pgxpool.Pool
	agent  Agent
	logger *slog.Logger
}

func New(pool *pgxpool.Pool, ag Agent, logger *slog.Logger) *Cleaner {
	if logger == nil {
		logger = slog.Default()
	}
	return &Cleaner{pool: pool, agent: ag, logger: logger}
}

// CleanupApplication deletes the application's runtime resources in the
// environment after verifying the application and environment belong
// together and to the organization.
func (c *Cleaner) CleanupApplication(ctx context.Context, organizationID, environmentID, applicationID uuid.UUID) error {
	var (
		orgID, projectID, envID, appID uuid.UUID
		appSlug, envSlug               string
	)
	err := c.pool.QueryRow(ctx, `SELECT p.organization_id, p.id, e.id, a.id, a.slug, e.slug
		FROM applications a JOIN projects p ON p.id = a.project_id JOIN environments e ON e.project_id = p.id
		WHERE a.id = $1 AND e.id = $2`, applicationID, environmentID).Scan(&orgID, &projectID, &envID, &appID, &appSlug, &envSlug)
	if err != nil {
		// Nothing left to clean if rows are already gone.
		return nil
	}
	if orgID != organizationID {
		return apperr.NotFound("application")
	}
	if c.agent == nil {
		return apperr.Unavailable("RUNTIME_UNAVAILABLE", "runtime agent is not configured; cannot remove application workloads")
	}
	ref := agent.ApplicationRef{
		OrganizationID: orgID, ProjectID: projectID, EnvironmentID: envID, ApplicationID: appID,
		ApplicationSlug: appSlug, EnvironmentSlug: envSlug,
	}
	dctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := c.agent.DeleteApplication(dctx, ref); err != nil {
		var se interface{ Error() string }
		if errors.As(err, &se) {
			c.logger.WarnContext(ctx, "runtime cleanup failed", "application_id", applicationID.String(), "error", se.Error())
		}
		return apperr.Unavailable("RUNTIME_CLEANUP_FAILED", "runtime workloads could not be removed; application was not deleted")
	}
	return nil
}
