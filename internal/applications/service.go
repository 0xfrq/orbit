package applications

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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
	"github.com/orbit-platform/orbit/internal/platform/security"
	"github.com/orbit-platform/orbit/internal/platform/slug"
)

// Cleaner tears down an application's runtime resources in one environment.
// The API wires an agent-backed implementation.
type Cleaner interface {
	CleanupApplication(ctx context.Context, organizationID, environmentID, applicationID uuid.UUID) error
}

type Service struct {
	pool    *pgxpool.Pool
	orgs    *organizations.Service
	cipher  *security.Cipher
	logger  *slog.Logger
	cleaner Cleaner
}

func NewService(pool *pgxpool.Pool, orgs *organizations.Service, cipher *security.Cipher, logger *slog.Logger) *Service {
	return &Service{pool: pool, orgs: orgs, cipher: cipher, logger: logger}
}

func (s *Service) SetCleaner(c Cleaner) { s.cleaner = c }

type RepositoryInput struct {
	Repository     string
	DefaultBranch  string
	InstallationID string
	AccessToken    string
}

type CreateInput struct {
	Name          string
	RepositoryID  *uuid.UUID
	DefaultBranch string
	Build         *BuildConfig
	Runtime       *RuntimeConfig
}

type UpdateInput struct {
	Name          *string
	RepositoryID  NullableUUID
	DefaultBranch *string
	Build         *BuildConfig
	Runtime       *RuntimeConfig
}

func validateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := len([]rune(name)); n < 1 || n > 100 {
		return "", apperr.Invalid("name", "must be between 1 and 100 characters")
	}
	return name, nil
}

func validateAccessToken(token string) error {
	if len(token) > 512 {
		return apperr.Invalid("access_token", "must be at most 512 characters")
	}
	for _, r := range token {
		if r <= 0x20 || r == 0x7f {
			return apperr.Invalid("access_token", "contains invalid whitespace or control characters")
		}
	}
	return nil
}

func validInstallationID(id string) bool {
	if len(id) > 100 {
		return false
	}
	for _, r := range id {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// CreateRepository connects (or reconnects) a GitHub repository for an
// organization. An optional access token is encrypted and write-only.
// CreateRepository is the handler-facing form taking raw field values.
func (s *Service) CreateRepository(ctx context.Context, orgID, actorID uuid.UUID, repository, defaultBranch, installationID, accessToken string) (Repository, error) {
	return s.ConnectRepository(ctx, orgID, actorID, RepositoryInput{Repository: repository, DefaultBranch: defaultBranch, InstallationID: installationID, AccessToken: accessToken})
}

func (s *Service) ConnectRepository(ctx context.Context, orgID, actorID uuid.UUID, in RepositoryInput) (Repository, error) {
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.RepositoriesManage); err != nil {
		return Repository{}, err
	}
	identifier := strings.TrimSpace(in.Repository)
	if !validRepository(identifier) {
		return Repository{}, apperr.Invalid("repository", "must be an owner/repository GitHub identifier")
	}
	branch := strings.TrimSpace(in.DefaultBranch)
	if branch != "" && !ValidBranch(branch) {
		return Repository{}, apperr.Invalid("default_branch", "is not a valid Git branch name")
	}
	installationID := strings.TrimSpace(in.InstallationID)
	if !validInstallationID(installationID) {
		return Repository{}, apperr.Invalid("installation_id", "may only contain letters, digits, hyphens and underscores")
	}
	token := strings.TrimSpace(in.AccessToken)
	if err := validateAccessToken(token); err != nil {
		return Repository{}, err
	}
	var ct []byte
	var keyVer *int
	hint := ""
	if token != "" {
		ciphertext, ver, err := s.cipher.Encrypt([]byte(token), CredentialAAD("github", identifier))
		if err != nil {
			return Repository{}, apperr.Internal(err)
		}
		ct, keyVer, hint = ciphertext, &ver, "configured"
	}

	var out Repository
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var existingID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM repository_connections
			WHERE organization_id = $1 AND provider = 'github' AND repository_identifier = $2 FOR UPDATE`, orgID, identifier).Scan(&existingID)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			err = tx.QueryRow(ctx, `INSERT INTO repository_connections
				(id, organization_id, provider, installation_id, repository_identifier, default_branch, credential_ciphertext, credential_key_version, credential_hint)
				VALUES ($1, $2, 'github', $3, $4, $5, $6, $7, $8)
				RETURNING id, organization_id, provider, installation_id, repository_identifier, default_branch, (credential_ciphertext IS NOT NULL), credential_hint, created_at, updated_at`,
				uuid.New(), orgID, installationID, identifier, orDefault(branch, "main"), ct, keyVer, hint).
				Scan(&out.ID, &out.OrganizationID, &out.Provider, &out.InstallationID, &out.Repository, &out.DefaultBranch, &out.HasCredential, &out.CredentialHint, &out.CreatedAt, &out.UpdatedAt)
			if database.IsUniqueViolation(err, "") {
				return apperr.Conflict("REPOSITORY_EXISTS", "this repository is already connected to the organization")
			}
		case err != nil:
			return err
		default:
			err = tx.QueryRow(ctx, `UPDATE repository_connections SET
					installation_id = CASE WHEN $2 <> '' THEN $2 ELSE installation_id END,
					default_branch = CASE WHEN $3 <> '' THEN $3 ELSE default_branch END,
					credential_ciphertext = CASE WHEN $4::bytea IS NOT NULL THEN $4::bytea ELSE credential_ciphertext END,
					credential_key_version = CASE WHEN $4::bytea IS NOT NULL THEN $5 ELSE credential_key_version END,
					credential_hint = CASE WHEN $4::bytea IS NOT NULL THEN $6 ELSE credential_hint END,
					updated_at = now()
				WHERE id = $1
				RETURNING id, organization_id, provider, installation_id, repository_identifier, default_branch, (credential_ciphertext IS NOT NULL), credential_hint, created_at, updated_at`,
				existingID, installationID, branch, ct, keyVer, hint).
				Scan(&out.ID, &out.OrganizationID, &out.Provider, &out.InstallationID, &out.Repository, &out.DefaultBranch, &out.HasCredential, &out.CredentialHint, &out.CreatedAt, &out.UpdatedAt)
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "repository.connected", ResourceType: "repository", ResourceID: &out.ID,
			Metadata: map[string]any{"provider": "github", "repository": out.Repository, "credential_configured": out.HasCredential},
		})
	})
	if err != nil {
		return Repository{}, wrap(err)
	}
	return out, nil
}

func orDefault(v, d string) string {
	if v == "" {
		return d
	}
	return v
}

// ListRepositories lists connected repositories for an organization.
func (s *Service) ListRepositories(ctx context.Context, orgID, actorID uuid.UUID) ([]Repository, error) {
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ApplicationsRead); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, organization_id, provider, installation_id, repository_identifier, default_branch,
		(credential_ciphertext IS NOT NULL), credential_hint, created_at, updated_at
		FROM repository_connections WHERE organization_id = $1 ORDER BY created_at DESC, id DESC`, orgID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Repository{}
	for rows.Next() {
		var r Repository
		if err := rows.Scan(&r.ID, &r.OrganizationID, &r.Provider, &r.InstallationID, &r.Repository, &r.DefaultBranch, &r.HasCredential, &r.CredentialHint, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, apperr.Internal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// DeleteRepository removes a connection. Applications referencing it keep
// their configuration with repository_id set to NULL by the FK and must be
// reconnected before their next deployment.
func (s *Service) DeleteRepository(ctx context.Context, repoID, actorID uuid.UUID) error {
	var orgID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT organization_id FROM repository_connections WHERE id = $1`, repoID).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return apperr.NotFound("repository")
	}
	if err != nil {
		return apperr.Internal(err)
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.RepositoriesManage); err != nil {
		return err
	}
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var identifier string
		err := tx.QueryRow(ctx, `DELETE FROM repository_connections WHERE id = $1 AND organization_id = $2 RETURNING repository_identifier`, repoID, orgID).Scan(&identifier)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("repository")
		}
		if err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "repository.disconnected", ResourceType: "repository", ResourceID: &repoID,
			Metadata: map[string]any{"repository": identifier},
		})
	})
	return wrap(err)
}

func (s *Service) checkRepositoryOrg(ctx context.Context, orgID, repoID uuid.UUID) error {
	var repoOrg uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT organization_id FROM repository_connections WHERE id = $1`, repoID).Scan(&repoOrg)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && repoOrg != orgID) {
		return apperr.Invalid("repository_id", "does not reference a repository connected to this organization")
	}
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// Create adds an application to a project.
func (s *Service) Create(ctx context.Context, projectID, actorID uuid.UUID, in CreateInput) (Application, error) {
	orgID, err := s.orgs.ProjectOrganization(ctx, projectID)
	if err != nil {
		return Application{}, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ApplicationsManage); err != nil {
		return Application{}, err
	}
	name, err := validateName(in.Name)
	if err != nil {
		return Application{}, err
	}
	var build BuildConfig
	if in.Build != nil {
		build = *in.Build
	} else {
		build = DefaultBuildConfig()
	}
	build.Normalize()
	runtimeCfg := DefaultRuntimeConfig()
	if in.Runtime != nil {
		runtimeCfg = *in.Runtime
	}
	runtimeCfg.Normalize()
	if err := build.Validate(); err != nil {
		return Application{}, err
	}
	if err := runtimeCfg.Validate(); err != nil {
		return Application{}, err
	}
	branch := strings.TrimSpace(in.DefaultBranch)
	if in.RepositoryID != nil {
		if err := s.checkRepositoryOrg(ctx, orgID, *in.RepositoryID); err != nil {
			return Application{}, err
		}
		if branch == "" {
			err := s.pool.QueryRow(ctx, `SELECT default_branch FROM repository_connections WHERE id = $1`, *in.RepositoryID).Scan(&branch)
			if err != nil {
				return Application{}, apperr.Internal(err)
			}
		}
	}
	if branch == "" {
		branch = "main"
	}
	if !ValidBranch(branch) {
		return Application{}, apperr.Invalid("default_branch", "is not a valid Git branch name")
	}
	buildJSON, _ := json.Marshal(build)
	runtimeJSON, _ := json.Marshal(runtimeCfg)

	base := slug.From(name, "app")
	appID := uuid.New()
	var out Application
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		found := false
		for i := 0; i < 6; i++ {
			candidate := base
			if i > 0 {
				candidate = slug.Suffix(base)
			}
			tag, err := tx.Exec(ctx, `INSERT INTO applications (id, project_id, name, slug, repository_id, default_branch, build_configuration, runtime_configuration)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
				ON CONFLICT (project_id, slug) DO NOTHING`,
				appID, projectID, name, candidate, in.RepositoryID, branch, buildJSON, runtimeJSON)
			if err != nil {
				if database.IsForeignKeyViolation(err, "") {
					return apperr.Invalid("repository_id", "does not reference a repository in this organization")
				}
				return err
			}
			if tag.RowsAffected() == 1 {
				out.ID, out.ProjectID, out.Name, out.Slug, out.RepositoryID, out.DefaultBranch = appID, projectID, name, candidate, in.RepositoryID, branch
				found = true
				break
			}
		}
		if !found {
			return apperr.Conflict("SLUG_TAKEN", "could not allocate a unique application slug; try another name")
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "application.created", ResourceType: "application", ResourceID: &out.ID,
			Metadata: map[string]any{"project_id": projectID, "name": name, "slug": out.Slug},
		})
	})
	if err != nil {
		return Application{}, wrap(err)
	}
	return s.Get(ctx, out.ID, actorID)
}

const appSelect = `SELECT a.id, a.project_id, a.name, a.slug, a.repository_id, a.default_branch, a.build_configuration, a.runtime_configuration,
	a.created_at, a.updated_at,
	r.id, r.provider, r.repository_identifier, r.default_branch, r.credential_ciphertext IS NOT NULL
	FROM applications a LEFT JOIN repository_connections r ON r.id = a.repository_id`

func scanApp(row pgx.Row) (Application, error) {
	var a Application
	var bRaw, rRaw []byte
	var repoID *uuid.UUID
	var repoProvider, repoIdentifier, repoBranch *string
	var repoCred *bool
	err := row.Scan(&a.ID, &a.ProjectID, &a.Name, &a.Slug, &a.RepositoryID, &a.DefaultBranch, &bRaw, &rRaw,
		&a.CreatedAt, &a.UpdatedAt,
		&repoID, &repoProvider, &repoIdentifier, &repoBranch, &repoCred)
	if err != nil {
		return a, err
	}
	if err := json.Unmarshal(bRaw, &a.BuildConfiguration); err != nil {
		return a, err
	}
	if err := json.Unmarshal(rRaw, &a.RuntimeConfiguration); err != nil {
		return a, err
	}
	a.BuildConfiguration.Normalize()
	a.RuntimeConfiguration.Normalize()
	if a.RepositoryID != nil && repoID != nil {
		a.Repository = &RepositoryRef{ID: *repoID, Provider: *repoProvider, Repository: *repoIdentifier, DefaultBranch: *repoBranch, HasCredential: repoCred != nil && *repoCred}
	}
	return a, nil
}

// List returns applications in a project ordered by creation time.
func (s *Service) List(ctx context.Context, projectID, actorID uuid.UUID) ([]Application, error) {
	orgID, err := s.orgs.ProjectOrganization(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ApplicationsRead); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, appSelect+` WHERE a.project_id = $1 ORDER BY a.created_at ASC, a.id ASC LIMIT 500`, projectID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Application{}
	for rows.Next() {
		a, err := scanApp(rows)
		if err != nil {
			return nil, apperr.Internal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// OrganizationOf returns the organization owning an application.
func (s *Service) OrganizationOf(ctx context.Context, appID uuid.UUID) (uuid.UUID, error) {
	return s.resolveOrg(ctx, appID)
}

func (s *Service) resolveOrg(ctx context.Context, appID uuid.UUID) (uuid.UUID, error) {
	var orgID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT p.organization_id FROM applications a JOIN projects p ON p.id = a.project_id WHERE a.id = $1`, appID).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, apperr.NotFound("application")
	}
	if err != nil {
		return uuid.Nil, apperr.Internal(err)
	}
	return orgID, nil
}

// Get returns one application.
func (s *Service) Get(ctx context.Context, appID, actorID uuid.UUID) (Application, error) {
	orgID, err := s.resolveOrg(ctx, appID)
	if err != nil {
		return Application{}, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ApplicationsRead); err != nil {
		return Application{}, err
	}
	row := s.pool.QueryRow(ctx, appSelect+` WHERE a.id = $1`, appID)
	a, err := scanApp(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Application{}, apperr.NotFound("application")
	}
	if err != nil {
		return Application{}, apperr.Internal(err)
	}
	return a, nil
}

// Update patches an application. Configuration objects replace the whole
// object after normalization and validation; changes take effect on the next
// deployment (use the runtime scale endpoint for live replica changes).
func (s *Service) Update(ctx context.Context, appID, actorID uuid.UUID, in UpdateInput) (Application, error) {
	orgID, err := s.resolveOrg(ctx, appID)
	if err != nil {
		return Application{}, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ApplicationsManage); err != nil {
		return Application{}, err
	}
	if in.Name == nil && !in.RepositoryID.Set && in.DefaultBranch == nil && in.Build == nil && in.Runtime == nil {
		return Application{}, apperr.Invalid("name", "at least one updatable field is required")
	}
	changed := []string{}
	var newName, newBranch string
	if in.Name != nil {
		newName, err = validateName(*in.Name)
		if err != nil {
			return Application{}, err
		}
		changed = append(changed, "name")
	}
	if in.DefaultBranch != nil {
		newBranch = strings.TrimSpace(*in.DefaultBranch)
		if !ValidBranch(newBranch) {
			return Application{}, apperr.Invalid("default_branch", "is not a valid Git branch name")
		}
		changed = append(changed, "default_branch")
	}
	var newBuildJSON, newRuntimeJSON []byte
	if in.Build != nil {
		b := *in.Build
		b.Normalize()
		if err := b.Validate(); err != nil {
			return Application{}, err
		}
		newBuildJSON, _ = json.Marshal(b)
		changed = append(changed, "build_configuration")
	}
	if in.Runtime != nil {
		r := *in.Runtime
		r.Normalize()
		if err := r.Validate(); err != nil {
			return Application{}, err
		}
		newRuntimeJSON, _ = json.Marshal(r)
		changed = append(changed, "runtime_configuration")
	}
	if in.RepositoryID.Set {
		if in.RepositoryID.Value != nil {
			if err := s.checkRepositoryOrg(ctx, orgID, *in.RepositoryID.Value); err != nil {
				return Application{}, err
			}
		}
		changed = append(changed, "repository_id")
	}
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Lock the application row so concurrent updates and deployment
		// creation serialize against this configuration snapshot.
		var name, branch string
		var buildRaw, runtimeRaw []byte
		err := tx.QueryRow(ctx, `SELECT name, default_branch, build_configuration, runtime_configuration FROM applications WHERE id = $1 FOR UPDATE`, appID).
			Scan(&name, &branch, &buildRaw, &runtimeRaw)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("application")
		}
		if err != nil {
			return err
		}
		if in.Name != nil {
			name = newName
		}
		if in.DefaultBranch != nil {
			branch = newBranch
		}
		if in.Build != nil {
			buildRaw = newBuildJSON
		}
		if in.Runtime != nil {
			runtimeRaw = newRuntimeJSON
		}
		repoIDClause := ""
		args := []any{name, branch, buildRaw, runtimeRaw, appID}
		if in.RepositoryID.Set {
			repoIDClause = ", repository_id = $6"
			args = append(args, in.RepositoryID.Value)
		}
		if _, err := tx.Exec(ctx, `UPDATE applications SET name = $1, default_branch = $2, build_configuration = $3, runtime_configuration = $4, updated_at = now()`+repoIDClause+` WHERE id = $5`, args...); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "application.updated", ResourceType: "application", ResourceID: &appID,
			Metadata: map[string]any{"fields": changed},
		})
	})
	if err != nil {
		return Application{}, wrap(err)
	}
	return s.Get(ctx, appID, actorID)
}

// Delete removes an application. It refuses while a deployment is in flight
// and asks the runtime cleaner to tear down workloads in every environment
// where the application has a RUNNING release.
func (s *Service) Delete(ctx context.Context, appID, actorID uuid.UUID) error {
	orgID, err := s.resolveOrg(ctx, appID)
	if err != nil {
		return err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.ProjectsUpdate); err != nil {
		return err
	}
	return database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		// Lock the application row: deployment creation also locks it, so no
		// new deployment can begin between the in-flight check and deletion.
		var name, slug string
		err := tx.QueryRow(ctx, `SELECT name, slug FROM applications WHERE id = $1 FOR UPDATE`, appID).Scan(&name, &slug)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("application")
		}
		if err != nil {
			return err
		}
		var inflight int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM deployments WHERE application_id = $1 AND status NOT IN ('RUNNING','FAILED','CANCELLED','ROLLED_BACK')`, appID).Scan(&inflight); err != nil {
			return err
		}
		if inflight > 0 {
			return apperr.Conflict("ACTIVE_DEPLOYMENTS", "application has a deployment in progress; wait for it to finish or cancel it")
		}
		if s.cleaner != nil {
			rows, err := tx.Query(ctx, `SELECT DISTINCT environment_id FROM deployments WHERE application_id = $1 AND status = 'RUNNING'`, appID)
			if err != nil {
				return err
			}
			var envs []uuid.UUID
			for rows.Next() {
				var envID uuid.UUID
				if err := rows.Scan(&envID); err != nil {
					rows.Close()
					return err
				}
				envs = append(envs, envID)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			for _, envID := range envs {
				if err := s.cleaner.CleanupApplication(ctx, orgID, envID, appID); err != nil {
					s.logger.WarnContext(ctx, "application runtime cleanup failed", "application_id", appID, "environment_id", envID, "error", err)
					return apperr.Unavailable("RUNTIME_CLEANUP_FAILED", "could not remove runtime workloads; application was not deleted")
				}
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM applications WHERE id = $1`, appID); err != nil {
			return err
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "application.deleted", ResourceType: "application", ResourceID: &appID,
			Metadata: map[string]any{"name": name, "slug": slug},
		})
	})
}

// Target is the configuration snapshot source for a new deployment.
type Target struct {
	ApplicationID    uuid.UUID
	ProjectID        uuid.UUID
	OrganizationID   uuid.UUID
	ProjectSlug      string
	Name             string
	Slug             string
	RepositoryID     uuid.UUID
	Provider         string
	Repository       string
	InstallationID   string
	RepositoryBranch string
	CredentialCipher []byte
	CredentialKeyVer *int
	DefaultBranch    string
	Build            BuildConfig
	Runtime          RuntimeConfig
}

// LoadTarget reads and validates the deployment target inside the caller's
// transaction, locking the application row against concurrent config updates.
// It fails with REPOSITORY_NOT_CONFIGURED when no repository is connected.
func LoadTarget(ctx context.Context, tx pgx.Tx, appID uuid.UUID) (Target, error) {
	var t Target
	var buildRaw, runtimeRaw []byte
	var repoID *uuid.UUID
	var provider, identifier, installationID, repoBranch *string
	err := tx.QueryRow(ctx, `SELECT a.id, a.project_id, p.organization_id, p.slug, a.name, a.slug,
			a.repository_id, a.default_branch, a.build_configuration, a.runtime_configuration,
			r.provider, r.repository_identifier, r.installation_id, r.default_branch, r.credential_ciphertext, r.credential_key_version
		FROM applications a
		JOIN projects p ON p.id = a.project_id
		LEFT JOIN repository_connections r ON r.id = a.repository_id
		WHERE a.id = $1
		FOR UPDATE OF a`, appID).
		Scan(&t.ApplicationID, &t.ProjectID, &t.OrganizationID, &t.ProjectSlug, &t.Name, &t.Slug,
			&repoID, &t.DefaultBranch, &buildRaw, &runtimeRaw,
			&provider, &identifier, &installationID, &repoBranch, &t.CredentialCipher, &t.CredentialKeyVer)
	if errors.Is(err, pgx.ErrNoRows) {
		return Target{}, apperr.NotFound("application")
	}
	if err != nil {
		return Target{}, err
	}
	if repoID == nil || provider == nil || identifier == nil || !validRepository(*identifier) {
		return Target{}, apperr.Conflict("REPOSITORY_NOT_CONFIGURED", "application has no connected repository; connect one before deploying")
	}
	t.RepositoryID = *repoID
	t.Provider = *provider
	t.Repository = *identifier
	if installationID != nil {
		t.InstallationID = *installationID
	}
	if repoBranch != nil {
		t.RepositoryBranch = *repoBranch
	}
	if err := json.Unmarshal(buildRaw, &t.Build); err != nil {
		return Target{}, apperr.Internal(err)
	}
	if err := json.Unmarshal(runtimeRaw, &t.Runtime); err != nil {
		return Target{}, apperr.Internal(err)
	}
	if err := NormalizeAndValidate(&t.Build, &t.Runtime); err != nil {
		return Target{}, err
	}
	return t, nil
}

// DecryptCredential opens a repository access token from a deployment
// source snapshot. Returns "" when no credential was stored. Callers must
// never log the returned value.
func DecryptCredential(cipher *security.Cipher, provider, identifier string, ct []byte, ver *int) (string, error) {
	if len(ct) == 0 {
		return "", nil
	}
	if ver == nil {
		return "", errors.New("repository credential key version is missing")
	}
	plain, err := cipher.Decrypt(ct, *ver, CredentialAAD(provider, identifier))
	if err != nil {
		return "", errors.New("repository credential could not be decrypted")
	}
	return string(plain), nil
}

// RepositoryOrg returns the organization owning a repository connection.
func (s *Service) RepositoryOrg(ctx context.Context, repoID uuid.UUID) (uuid.UUID, error) {
	var orgID uuid.UUID
	err := s.pool.QueryRow(ctx, `SELECT organization_id FROM repository_connections WHERE id = $1`, repoID).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, apperr.NotFound("repository")
	}
	if err != nil {
		return uuid.Nil, apperr.Internal(err)
	}
	return orgID, nil
}

var _ = time.Now

func wrap(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := apperr.As(err); ok {
		return err
	}
	return apperr.Internal(err)
}
