// Package projects owns projects and their environments. Projects belong to an
// organization; environments belong to a project and are the target of
// deployments and environment-scoped configuration.
package projects

import (
	"context"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/audit"
	"github.com/orbit-platform/orbit/internal/authz"
	"github.com/orbit-platform/orbit/internal/organizations"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/database"
	"github.com/orbit-platform/orbit/internal/platform/slug"
)

type Project struct {
	ID             uuid.UUID `json:"id"`
	OrganizationID uuid.UUID `json:"organization_id"`
	Name           string    `json:"name"`
	Slug           string    `json:"slug"`
	Description    string    `json:"description"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type Environment struct {
	ID        uuid.UUID `json:"id"`
	ProjectID uuid.UUID `json:"project_id"`
	Name      string    `json:"name"`
	Slug      string    `json:"slug"`
	CreatedAt time.Time `json:"created_at"`
}

type ProjectDetail struct {
	Project
	Environments []Environment `json:"environments"`
}

var slugPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,28}[a-z0-9])?$`)

// Cleaner removes runtime resources for an application in one environment.
// The API wires the agent-backed implementation; nil skips cleanup in tests.
type Cleaner interface {
	CleanupApplication(ctx context.Context, organizationID, environmentID, applicationID uuid.UUID) error
}

type Service struct {
	pool    *pgxpool.Pool
	orgs    *organizations.Service
	logger  *slog.Logger
	cleaner Cleaner
}

func NewService(pool *pgxpool.Pool, orgs *organizations.Service, logger *slog.Logger) *Service {
	return &Service{pool: pool, orgs: orgs, logger: logger}
}

// SetCleaner wires optional runtime cleanup used when projects are deleted.
func (s *Service) SetCleaner(c Cleaner) { s.cleaner = c }

func validateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := len([]rune(name)); n < 1 || n > 100 {
		return "", apperr.Invalid("name", "must be between 1 and 100 characters")
	}
	return name, nil
}

var defaultEnvironments = []struct{ Name, Slug string }{
	{"Production", "production"},
	{"Staging", "staging"},
	{"Development", "development"},
}

// Create creates a project and its three default environments in one
// transaction.
func (s *Service) Create(ctx context.Context, orgID, actorID uuid.UUID, name, description string) (ProjectDetail, error) {
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ProjectsCreate); err != nil {
		return ProjectDetail{}, err
	}
	name, err := validateName(name)
	if err != nil {
		return ProjectDetail{}, err
	}
	description = strings.TrimSpace(description)
	if len(description) > 500 {
		return ProjectDetail{}, apperr.Invalid("description", "must be at most 500 characters")
	}
	base := slug.From(name, "project")
	var out ProjectDetail
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		candidate := base
		found := false
		for i := 0; i < 6; i++ {
			err := tx.QueryRow(ctx, `INSERT INTO projects (organization_id, name, slug, description)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (organization_id, slug) DO NOTHING
				RETURNING id, organization_id, name, slug, description, created_at, updated_at`,
				orgID, name, candidate, description).
				Scan(&out.ID, &out.OrganizationID, &out.Name, &out.Slug, &out.Description, &out.CreatedAt, &out.UpdatedAt)
			if err == nil {
				found = true
				break
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			candidate = slug.Suffix(base)
		}
		if !found {
			return apperr.Conflict("SLUG_TAKEN", "could not allocate a unique project slug; try another name")
		}
		for _, env := range defaultEnvironments {
			var e Environment
			if err := tx.QueryRow(ctx, `INSERT INTO environments (project_id, name, slug) VALUES ($1, $2, $3)
				RETURNING id, project_id, name, slug, created_at`, out.ID, env.Name, env.Slug).
				Scan(&e.ID, &e.ProjectID, &e.Name, &e.Slug, &e.CreatedAt); err != nil {
				return err
			}
			out.Environments = append(out.Environments, e)
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "project.created", ResourceType: "project", ResourceID: &out.ID,
			Metadata: map[string]any{"name": name, "slug": out.Slug},
		})
	})
	if err != nil {
		return ProjectDetail{}, wrapInternal(err)
	}
	return out, nil
}

// projectOrg resolves the owning organization of a project. It returns
// NOT_FOUND when the project does not exist; membership is checked separately.
func (s *Service) projectOrg(ctx context.Context, projectID uuid.UUID) (uuid.UUID, error) {
	var orgID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT organization_id FROM projects WHERE id = $1`, projectID).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, apperr.NotFound("project")
	}
	if err != nil {
		return uuid.Nil, apperr.Internal(err)
	}
	return orgID, nil
}

// List returns projects ordered by (created_at DESC, id DESC). When orgID is
// provided the caller's membership in that organization is required;
// otherwise only projects in organizations the caller belongs to are returned.
func (s *Service) List(ctx context.Context, actorID uuid.UUID, orgID *uuid.UUID, limit int, cursor *Cursor) ([]Project, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	q := `SELECT p.id, p.organization_id, p.name, p.slug, p.description, p.created_at, p.updated_at
		FROM projects p`
	args := []any{}
	if orgID != nil {
		if _, err := s.orgs.Authorize(ctx, *orgID, actorID, authz.ProjectsRead); err != nil {
			return nil, err
		}
		q += ` WHERE p.organization_id = $1`
		args = append(args, *orgID)
	} else {
		q += ` JOIN organization_members m ON m.organization_id = p.organization_id AND m.user_id = $1`
		args = append(args, actorID)
	}
	if cursor != nil {
		n := len(args)
		q += ` AND (p.created_at, p.id) < ($` + itoa(n+1) + `, $` + itoa(n+2) + `)`
		args = append(args, cursor.CreatedAt, cursor.ID)
	}
	q += ` ORDER BY p.created_at DESC, p.id DESC LIMIT $` + itoa(len(args)+1)
	args = append(args, limit+1)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Project{}
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.OrganizationID, &p.Name, &p.Slug, &p.Description, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, apperr.Internal(err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// Get returns a project and its environments after an OrgRead check.
func (s *Service) Get(ctx context.Context, projectID, actorID uuid.UUID) (ProjectDetail, error) {
	orgID, err := s.projectOrg(ctx, projectID)
	if err != nil {
		return ProjectDetail{}, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ProjectsRead); err != nil {
		return ProjectDetail{}, err
	}
	var out ProjectDetail
	err = s.pool.QueryRow(ctx, `SELECT id, organization_id, name, slug, description, created_at, updated_at
		FROM projects WHERE id = $1`, projectID).
		Scan(&out.ID, &out.OrganizationID, &out.Name, &out.Slug, &out.Description, &out.CreatedAt, &out.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ProjectDetail{}, apperr.NotFound("project")
	}
	if err != nil {
		return ProjectDetail{}, apperr.Internal(err)
	}
	envs, err := s.listEnvironments(ctx, projectID)
	if err != nil {
		return ProjectDetail{}, err
	}
	out.Environments = envs
	return out, nil
}

func (s *Service) listEnvironments(ctx context.Context, projectID uuid.UUID) ([]Environment, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, project_id, name, slug, created_at FROM environments
		WHERE project_id = $1 ORDER BY created_at ASC, id ASC`, projectID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Environment{}
	for rows.Next() {
		var e Environment
		if err := rows.Scan(&e.ID, &e.ProjectID, &e.Name, &e.Slug, &e.CreatedAt); err != nil {
			return nil, apperr.Internal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// Update edits a project's name and/or description. The slug is immutable.
func (s *Service) Update(ctx context.Context, projectID, actorID uuid.UUID, name, description *string) (Project, error) {
	orgID, err := s.projectOrg(ctx, projectID)
	if err != nil {
		return Project{}, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ProjectsUpdate); err != nil {
		return Project{}, err
	}
	if name == nil && description == nil {
		return Project{}, apperr.Invalid("name", "at least one of name or description is required")
	}
	var cleanName, cleanDesc string
	if name != nil {
		cleanName, err = validateName(*name)
		if err != nil {
			return Project{}, err
		}
	}
	if description != nil {
		cleanDesc = strings.TrimSpace(*description)
		if len(cleanDesc) > 500 {
			return Project{}, apperr.Invalid("description", "must be at most 500 characters")
		}
	}
	var out Project
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE projects SET
				name = COALESCE($2, name),
				description = COALESCE($3, description),
				updated_at = now()
			WHERE id = $1
			RETURNING id, organization_id, name, slug, description, created_at, updated_at`,
			projectID, name, description).
			Scan(&out.ID, &out.OrganizationID, &out.Name, &out.Slug, &out.Description, &out.CreatedAt, &out.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("project")
		}
		if err != nil {
			return err
		}
		meta := map[string]any{}
		if name != nil {
			meta["name"] = cleanName
		}
		if description != nil {
			meta["description_changed"] = true
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "project.updated", ResourceType: "project", ResourceID: &projectID, Metadata: meta,
		})
	})
	if err != nil {
		return Project{}, wrapInternal(err)
	}
	return out, nil
}

// Delete removes a project after checking permissions, refusing while a
// deployment is in flight, and asking the runtime agent to clean up workloads.
func (s *Service) Delete(ctx context.Context, projectID, actorID uuid.UUID) error {
	orgID, err := s.projectOrg(ctx, projectID)
	if err != nil {
		return err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ProjectsDelete); err != nil {
		return err
	}
	if err := s.cleanupProjectRuntime(ctx, projectID, orgID); err != nil {
		return err
	}
	return database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var inflight int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM deployments
			WHERE project_id = $1 AND status NOT IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK')`, projectID).Scan(&inflight); err != nil {
			return err
		}
		if inflight > 0 {
			return apperr.Conflict("ACTIVE_DEPLOYMENTS", "project has deployments in progress; wait for them to finish or cancel them first")
		}
		var name, slug string
		if err := tx.QueryRow(ctx, `DELETE FROM projects WHERE id = $1 RETURNING name, slug`, projectID).Scan(&name, &slug); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.NotFound("project")
			}
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "project.deleted", ResourceType: "project", ResourceID: &projectID,
			Metadata: map[string]any{"name": name, "slug": slug},
		})
	})
}

// cleanupProjectRuntime gathers every application with a live environment
// deployment and asks the runtime cleaner to tear it down. Refuses to proceed
// while a deployment is in flight so partial cleanup cannot race a rollout.
func (s *Service) cleanupProjectRuntime(ctx context.Context, projectID, orgID uuid.UUID) error {
	var inflight int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deployments
		WHERE project_id = $1 AND status NOT IN ('RUNNING', 'FAILED', 'CANCELLED', 'ROLLED_BACK')`, projectID).Scan(&inflight); err != nil {
		return apperr.Internal(err)
	}
	if inflight > 0 {
		return apperr.Conflict("ACTIVE_DEPLOYMENTS", "project has deployments in progress; wait for them to finish or cancel them first")
	}
	if s.cleaner == nil {
		return nil
	}
	rows, err := s.pool.Query(ctx, `SELECT a.id, d.environment_id
		FROM applications a JOIN deployments d ON d.id = a.current_deployment_id
		WHERE a.project_id = $1`, projectID)
	if err != nil {
		return apperr.Internal(err)
	}
	type target struct{ appID, envID uuid.UUID }
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.appID, &t.envID); err != nil {
			rows.Close()
			return apperr.Internal(err)
		}
		targets = append(targets, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return apperr.Internal(err)
	}
	for _, t := range targets {
		if err := s.cleaner.CleanupApplication(ctx, orgID, t.envID, t.appID); err != nil {
			s.logger.WarnContext(ctx, "runtime cleanup failed", "application_id", t.appID, "environment_id", t.envID, "error", err)
			return apperr.Unavailable("RUNTIME_CLEANUP_FAILED", "could not remove runtime workloads; project was not deleted")
		}
	}
	return nil
}

// CreateEnvironment adds a named environment to a project.
func (s *Service) CreateEnvironment(ctx context.Context, projectID, actorID uuid.UUID, name, envSlug string) (Environment, error) {
	orgID, err := s.projectOrg(ctx, projectID)
	if err != nil {
		return Environment{}, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ProjectsUpdate); err != nil {
		return Environment{}, err
	}
	name = strings.TrimSpace(name)
	if n := len([]rune(name)); n < 1 || n > 100 {
		return Environment{}, apperr.Invalid("name", "must be between 1 and 100 characters")
	}
	envSlug = strings.ToLower(strings.TrimSpace(envSlug))
	if envSlug == "" {
		envSlug = slug.From(name, "env")
	}
	if !slugPattern.MatchString(envSlug) || len(envSlug) > 30 {
		return Environment{}, apperr.Invalid("slug", "must be 1-30 lowercase letters, digits or hyphens, starting and ending alphanumeric")
	}
	var out Environment
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO environments (project_id, name, slug) VALUES ($1, $2, $3)
			RETURNING id, project_id, name, slug, created_at`, projectID, name, envSlug).
			Scan(&out.ID, &out.ProjectID, &out.Name, &out.Slug, &out.CreatedAt)
		if database.IsUniqueViolation(err, "environments_project_id_slug_key") {
			return apperr.Conflict("ENVIRONMENT_EXISTS", "an environment with this slug already exists in the project")
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "environment.created", ResourceType: "environment", ResourceID: &out.ID,
			Metadata: map[string]any{"project_id": projectID, "slug": envSlug},
		})
	})
	if err != nil {
		return Environment{}, wrapInternal(err)
	}
	return out, nil
}

// DeleteEnvironment removes an environment that has no deployment history.
// Environments with deployments are kept so release history stays immutable.
func (s *Service) DeleteEnvironment(ctx context.Context, envID, actorID uuid.UUID) error {
	var orgID, projectID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT p.organization_id, e.project_id FROM environments e JOIN projects p ON p.id = e.project_id WHERE e.id = $1`, envID).
		Scan(&orgID, &projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return apperr.NotFound("environment")
	}
	if err != nil {
		return apperr.Internal(err)
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ProjectsUpdate); err != nil {
		return err
	}
	return database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var deps int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM deployments WHERE environment_id = $1`, envID).Scan(&deps); err != nil {
			return err
		}
		if deps > 0 {
			return apperr.Conflict("ENVIRONMENT_HAS_DEPLOYMENTS", "environments with deployment history cannot be deleted")
		}
		if _, err := tx.Exec(ctx, `DELETE FROM environments WHERE id = $1`, envID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "environment.deleted", ResourceType: "environment", ResourceID: &envID,
			Metadata: map[string]any{"project_id": projectID},
		})
	})
}

// EnvironmentOrg resolves the owning organization of an environment.
func (s *Service) EnvironmentOrg(ctx context.Context, envID uuid.UUID) (uuid.UUID, error) {
	var orgID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT p.organization_id FROM environments e JOIN projects p ON p.id = e.project_id WHERE e.id = $1`, envID).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, apperr.NotFound("environment")
	}
	if err != nil {
		return uuid.Nil, apperr.Internal(err)
	}
	return orgID, nil
}

// Cursor is a keyset position.
type Cursor struct {
	CreatedAt time.Time
	ID        uuid.UUID
}

func wrapInternal(err error) error {
	if _, ok := apperr.As(err); ok {
		return err
	}
	return apperr.Internal(err)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
