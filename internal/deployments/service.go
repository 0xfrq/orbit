package deployments

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/applications"
	"github.com/orbit-platform/orbit/internal/audit"
	"github.com/orbit-platform/orbit/internal/authz"
	"github.com/orbit-platform/orbit/internal/events"
	"github.com/orbit-platform/orbit/internal/organizations"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/database"
	"github.com/orbit-platform/orbit/internal/platform/observability"
	"github.com/orbit-platform/orbit/internal/platform/security"
	"github.com/orbit-platform/orbit/internal/secrets"
)

// Deployment is the API and worker view of a deployment revision. Sensitive
// columns (source credentials, secrets snapshot, variables snapshot, internal
// worker metadata) are never serialized to API clients.
type Deployment struct {
	ID                   uuid.UUID       `json:"id"`
	ProjectID            uuid.UUID       `json:"project_id"`
	ApplicationID        uuid.UUID       `json:"application_id"`
	EnvironmentID        uuid.UUID       `json:"environment_id"`
	ReleaseNumber        int64           `json:"release_number"`
	Kind                 string          `json:"kind"`
	Status               Status          `json:"status"`
	StatusReason         string          `json:"status_reason"`
	Branch               string          `json:"branch"`
	CommitSHA            string          `json:"commit_sha"`
	CommitMessage        string          `json:"commit_message"`
	ImageRef             string          `json:"image_ref"`
	ImageDigest          string          `json:"image_digest"`
	BuildConfiguration   json.RawMessage `json:"build_configuration"`
	RuntimeConfiguration json.RawMessage `json:"runtime_configuration"`
	VariablesSnapshot    json.RawMessage `json:"-"`
	SecretsSnapshot      []byte          `json:"-"`
	SecretsKeyVersion    *int            `json:"-"`
	Source               json.RawMessage `json:"-"`
	DesiredState         json.RawMessage `json:"desired_state"`
	ObservedState        json.RawMessage `json:"observed_state"`
	RollbackOf           *uuid.UUID      `json:"rollback_of"`
	SupersedesID         *uuid.UUID      `json:"supersedes_id"`
	IngressURL           string          `json:"ingress_url"`
	RequestedBy          *uuid.UUID      `json:"requested_by"`
	RequestedByKind      string          `json:"requested_by_kind"`
	CancelRequestedAt    *time.Time      `json:"cancel_requested_at"`
	WorkerID             string          `json:"-"`
	LastHeartbeatAt      *time.Time      `json:"-"`
	StartedAt            *time.Time      `json:"started_at"`
	CompletedAt          *time.Time      `json:"completed_at"`
	CreatedAt            time.Time       `json:"created_at"`
	UpdatedAt            time.Time       `json:"updated_at"`
}

const depCols = `id, project_id, application_id, environment_id, release_number, kind, status, status_reason,
	branch, commit_sha, commit_message, image_ref, image_digest,
	build_configuration, runtime_configuration, variables_snapshot, secrets_snapshot, secrets_snapshot_key_version,
	source, desired_state, observed_state, rollback_of, supersedes_id, ingress_url,
	requested_by, requested_by_kind, cancel_requested_at, worker_id, last_heartbeat_at,
	started_at, completed_at, created_at, updated_at`

func rawOrEmpty(b []byte) json.RawMessage {
	if len(b) == 0 {
		return json.RawMessage("{}")
	}
	return json.RawMessage(b)
}

func scanDeployment(row pgx.Row) (Deployment, error) {
	var (
		d                                             Deployment
		kind, status, reqKind                         string
		buildRaw, runtimeRaw, varsRaw, srcRaw, desRaw []byte
		obsRaw                                        []byte
	)
	err := row.Scan(&d.ID, &d.ProjectID, &d.ApplicationID, &d.EnvironmentID, &d.ReleaseNumber, &kind, &status, &d.StatusReason,
		&d.Branch, &d.CommitSHA, &d.CommitMessage, &d.ImageRef, &d.ImageDigest,
		&buildRaw, &runtimeRaw, &varsRaw, &d.SecretsSnapshot, &d.SecretsKeyVersion,
		&srcRaw, &desRaw, &obsRaw, &d.RollbackOf, &d.SupersedesID, &d.IngressURL,
		&d.RequestedBy, &reqKind, &d.CancelRequestedAt, &d.WorkerID, &d.LastHeartbeatAt,
		&d.StartedAt, &d.CompletedAt, &d.CreatedAt, &d.UpdatedAt)
	if err != nil {
		return d, err
	}
	d.Kind, d.Status, d.RequestedByKind = kind, Status(status), reqKind
	d.BuildConfiguration = rawOrEmpty(buildRaw)
	d.RuntimeConfiguration = rawOrEmpty(runtimeRaw)
	d.VariablesSnapshot = rawOrEmpty(varsRaw)
	d.Source = rawOrEmpty(srcRaw)
	d.DesiredState = rawOrEmpty(desRaw)
	d.ObservedState = rawOrEmpty(obsRaw)
	return d, nil
}

type Service struct {
	pool    *pgxpool.Pool
	orgs    *organizations.Service
	apps    *applications.Service
	secrets *secrets.Service
	cipher  *security.Cipher
	logger  *slog.Logger
	metrics *observability.Metrics
}

func NewService(pool *pgxpool.Pool, orgs *organizations.Service, apps *applications.Service, secretsSvc *secrets.Service, cipher *security.Cipher, logger *slog.Logger) *Service {
	return &Service{pool: pool, orgs: orgs, apps: apps, secrets: secretsSvc, cipher: cipher, logger: logger}
}

// SetMetrics attaches lifecycle metrics collectors.
func (s *Service) SetMetrics(m *observability.Metrics) { s.metrics = m }

// SnapshotAAD binds the encrypted environment snapshot to an environment so a
// snapshot cannot be transplanted across environments.
func SnapshotAAD(environmentID uuid.UUID) []byte {
	return []byte("orbit:deployment-snapshot:" + environmentID.String())
}

var commitSHARe = regexp.MustCompile(`^[0-9a-f]{40}$`)

// SnapshotJSON is the encrypted-at-rest content of secrets_snapshot.
type SnapshotJSON struct {
	Variables map[string]string `json:"variables"`
	Secrets   map[string]string `json:"secrets"`
}

// ResolveSnapshot decrypts a deployment's captured environment snapshot. The
// returned maps contain plaintext secret values and must never be logged.
func (s *Service) ResolveSnapshot(rec Deployment) (SnapshotJSON, error) {
	out := SnapshotJSON{Variables: map[string]string{}, Secrets: map[string]string{}}
	if len(rec.SecretsSnapshot) == 0 {
		return out, nil
	}
	if rec.SecretsKeyVersion == nil {
		return out, errors.New("deployment snapshot key version missing")
	}
	plain, err := s.cipher.Decrypt(rec.SecretsSnapshot, *rec.SecretsKeyVersion, SnapshotAAD(rec.EnvironmentID))
	if err != nil {
		return out, errors.New("deployment snapshot could not be decrypted")
	}
	if err := json.Unmarshal(plain, &out); err != nil {
		return out, errors.New("deployment snapshot is malformed")
	}
	if out.Variables == nil {
		out.Variables = map[string]string{}
	}
	if out.Secrets == nil {
		out.Secrets = map[string]string{}
	}
	return out, nil
}

// SourceSnapshot is the repository source metadata captured when a deployment
// is created. CredentialCiphertext is encrypted and base64-encoded in JSON.
type SourceSnapshot struct {
	RepositoryID         string `json:"repository_id"`
	Provider             string `json:"provider"`
	Repository           string `json:"repository"`
	InstallationID       string `json:"installation_id"`
	DefaultBranch        string `json:"default_branch"`
	CredentialCiphertext string `json:"credential_ciphertext,omitempty"`
	CredentialKeyVersion *int   `json:"credential_key_version,omitempty"`
}

// ParseSource decodes a deployment's source snapshot.
func ParseSource(dep Deployment) (SourceSnapshot, error) {
	var src SourceSnapshot
	if err := json.Unmarshal(dep.Source, &src); err != nil {
		return src, errors.New("deployment source snapshot is malformed")
	}
	return src, nil
}

func (s *Service) authorizeAppAction(ctx context.Context, appID, actorID uuid.UUID, action authz.Action) (uuid.UUID, error) {
	orgID, err := s.orgs.ProjectOrganizationByApplication(ctx, appID)
	if err != nil {
		return uuid.Nil, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, action); err != nil {
		return uuid.Nil, err
	}
	return orgID, nil
}

func validateIdempotencyKey(key string) error {
	if key == "" {
		return nil
	}
	if len(key) < 8 || len(key) > 200 {
		return apperr.Invalid("Idempotency-Key", "must be between 8 and 200 characters")
	}
	for _, r := range key {
		if r < 0x21 || r > 0x7e {
			return apperr.Invalid("Idempotency-Key", "must contain only printable ASCII characters without spaces")
		}
	}
	return nil
}

// CreateInput describes a request to deploy an application.
type CreateInput struct {
	ApplicationID  uuid.UUID
	EnvironmentID  uuid.UUID
	Branch         string
	CommitSHA      string
	IdempotencyKey string
	RequestHash    string
}

// reserveOperation implements DB-backed idempotency. It inserts a PENDING
// operation, or detects an existing one: a completed operation with the same
// request hash returns the original result; a different hash is rejected.
func (s *Service) reserveOperation(ctx context.Context, tx pgx.Tx, orgID uuid.UUID, opType string, targetID uuid.UUID, key, hash string) (uuid.UUID, *Deployment, error) {
	if key == "" {
		return uuid.Nil, nil, nil
	}
	var opID uuid.UUID
	err := tx.QueryRow(ctx, `INSERT INTO operations (organization_id, operation_type, target_resource_type, target_resource_id, idempotency_key, request_hash, status)
		VALUES ($1, $2, 'application', $3, $4, $5, 'PENDING')
		ON CONFLICT (organization_id, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
		RETURNING id`, orgID, opType, targetID, key, hash).Scan(&opID)
	if err == nil {
		return opID, nil, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, nil, err
	}
	var existingType, existingHash, status string
	var resultID *uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT id, operation_type, request_hash, status, result_resource_id
		FROM operations WHERE organization_id = $1 AND idempotency_key = $2 FOR UPDATE`, orgID, key).
		Scan(&opID, &existingType, &existingHash, &status, &resultID); err != nil {
		return uuid.Nil, nil, err
	}
	if existingType != opType || existingHash != hash {
		return uuid.Nil, nil, apperr.Conflict("IDEMPOTENCY_KEY_REUSED", "Idempotency-Key was already used with a different request")
	}
	if status != "COMPLETED" || resultID == nil {
		return uuid.Nil, nil, apperr.Conflict("IDEMPOTENCY_IN_PROGRESS", "a request with this Idempotency-Key is still being processed")
	}
	dep, err := scanDeployment(tx.QueryRow(ctx, `SELECT `+depCols+` FROM deployments WHERE id = $1`, *resultID))
	if err != nil {
		return uuid.Nil, nil, err
	}
	return opID, &dep, nil
}

func (s *Service) completeOperation(ctx context.Context, tx pgx.Tx, opID, resultID uuid.UUID, status int) error {
	if opID == uuid.Nil {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE operations SET status = 'COMPLETED', result_resource_id = $2, response_code = $3, completed_at = now()
		WHERE id = $1`, opID, resultID, status)
	return err
}

func envSlugForProject(ctx context.Context, tx pgx.Tx, envID, projectID uuid.UUID) (string, error) {
	var slug string
	err := tx.QueryRow(ctx, `SELECT slug FROM environments WHERE id = $1 AND project_id = $2`, envID, projectID).Scan(&slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", apperr.Invalid("environment_id", "environment does not exist in this application's project")
	}
	return slug, err
}

func nextReleaseNumber(ctx context.Context, tx pgx.Tx, appID uuid.UUID) (int64, error) {
	var n int64
	err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(release_number), 0) + 1 FROM deployments WHERE application_id = $1`, appID).Scan(&n)
	return n, err
}

func (s *Service) hasInflight(ctx context.Context, tx pgx.Tx, appID, envID uuid.UUID) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM deployments WHERE application_id = $1 AND environment_id = $2
		AND status NOT IN ('RUNNING','FAILED','CANCELLED','ROLLED_BACK'))`, appID, envID).Scan(&exists)
	return exists, err
}

func deploymentConflict() error {
	return apperr.Conflict("DEPLOYMENT_CONFLICT", "another deployment is already in progress for this application and environment")
}

// CreateDeployment persists a QUEUED deployment revision and its outbox event
// in one transaction. It returns replayed=true for an idempotent retry.
func (s *Service) CreateDeployment(ctx context.Context, actorID uuid.UUID, in CreateInput) (Deployment, bool, error) {
	if err := validateIdempotencyKey(in.IdempotencyKey); err != nil {
		return Deployment{}, false, err
	}
	if in.EnvironmentID == uuid.Nil {
		return Deployment{}, false, apperr.Invalid("environment_id", "is required")
	}
	var out Deployment
	replayed := false
	now := time.Now().UTC()
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		target, err := applications.LoadTarget(ctx, tx, in.ApplicationID)
		if err != nil {
			return mapAppErr(err)
		}
		if _, err := s.orgs.Authorize(ctx, target.OrganizationID, actorID, authz.DeploymentsCreate); err != nil {
			return err
		}
		if _, err := envSlugForProject(ctx, tx, in.EnvironmentID, target.ProjectID); err != nil {
			return err
		}
		opID, existing, err := s.reserveOperation(ctx, tx, target.OrganizationID, "deployment.create", in.ApplicationID, in.IdempotencyKey, in.RequestHash)
		if err != nil {
			return mapAppErr(err)
		}
		if existing != nil {
			out, replayed = *existing, true
			return nil
		}
		if target.RepositoryID == uuid.Nil {
			return apperr.Conflict("REPOSITORY_NOT_CONFIGURED", "application has no connected repository; connect a repository before deploying")
		}
		branch := strings.TrimSpace(in.Branch)
		if branch == "" {
			branch = target.RepositoryBranch
		}
		if branch == "" {
			branch = target.DefaultBranch
		}
		if branch == "" {
			branch = "main"
		}
		if !applications.ValidBranch(branch) {
			return apperr.Invalid("branch", "is not a valid Git branch name")
		}
		commit := strings.ToLower(strings.TrimSpace(in.CommitSHA))
		if commit != "" && !commitSHARe.MatchString(commit) {
			return apperr.Invalid("commit_sha", "must be a 40-character lowercase hexadecimal Git commit SHA")
		}
		inflight, err := s.hasInflight(ctx, tx, in.ApplicationID, in.EnvironmentID)
		if err != nil {
			return err
		}
		if inflight {
			return deploymentConflict()
		}
		release, err := nextReleaseNumber(ctx, tx, in.ApplicationID)
		if err != nil {
			return err
		}
		buildJSON, _ := json.Marshal(target.Build)
		runtimeJSON, _ := json.Marshal(target.Runtime)
		src := SourceSnapshot{
			RepositoryID: target.RepositoryID.String(), Provider: target.Provider, Repository: target.Repository,
			InstallationID: target.InstallationID, DefaultBranch: target.RepositoryBranch,
			CredentialKeyVersion: target.CredentialKeyVer,
		}
		if len(target.CredentialCipher) > 0 {
			src.CredentialCiphertext = base64.StdEncoding.EncodeToString(target.CredentialCipher)
		}
		srcJSON, _ := json.Marshal(src)
		envCfg, err := s.secrets.ResolveForSnapshot(ctx, tx, in.EnvironmentID)
		if err != nil {
			return err
		}
		secretsJSON, _ := json.Marshal(envCfg.Secrets)
		snapCT, snapVer, err := s.cipher.Encrypt(secretsJSON, SnapshotAAD(in.EnvironmentID))
		if err != nil {
			return apperr.Internal(err)
		}
		depID := uuid.New()
		_, err = tx.Exec(ctx, `INSERT INTO deployments
			(id, project_id, application_id, environment_id, release_number, kind, status, status_reason, branch, commit_sha,
			 build_configuration, runtime_configuration, variables_snapshot, secrets_snapshot, secrets_snapshot_key_version,
			 source, desired_state, observed_state, requested_by, requested_by_kind, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,'deploy','QUEUED','',$6,$7,$8,$9,$10,$11,$12,$13,'{}','{}',$14,'user',$15,$15)`,
			depID, target.ProjectID, in.ApplicationID, in.EnvironmentID, release, branch, commit,
			buildJSON, runtimeJSON, envCfg.Variables, snapCT, snapVer, srcJSON, actorID, now)
		if err != nil {
			if database.IsUniqueViolation(err, "deployments_one_inflight_per_app_env") {
				return deploymentConflict()
			}
			return err
		}
		if err := appendEvent(ctx, tx, depID, "deployment.requested", "deployment queued", map[string]any{
			"kind": "deploy", "environment_id": in.EnvironmentID, "branch": branch, "release_number": release,
		}); err != nil {
			return err
		}
		if _, err := events.Enqueue(ctx, tx, "deployment", depID, events.TypeDeploymentRequested, events.DeploymentPayload{
			DeploymentID: depID.String(), ApplicationID: in.ApplicationID.String(), EnvironmentID: in.EnvironmentID.String(),
			Kind: "deploy", ReleaseNumber: release, Status: string(StatusQueued),
		}); err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, audit.Entry{
			OrganizationID: target.OrganizationID, ActorID: &actorID, Action: "deployment.requested", ResourceType: "deployment", ResourceID: &depID,
			Metadata: map[string]any{"environment_id": in.EnvironmentID, "branch": branch, "commit_sha": commit, "release_number": release, "kind": "deploy"},
		}); err != nil {
			return err
		}
		if err := s.completeOperation(ctx, tx, opID, depID, 201); err != nil {
			return err
		}
		out, err = scanDeployment(tx.QueryRow(ctx, `SELECT `+depCols+` FROM deployments WHERE id = $1`, depID))
		return err
	})
	if err != nil {
		return Deployment{}, false, mapAppErr(err)
	}
	if s.metrics != nil && !replayed {
		s.metrics.Deployments.WithLabelValues("requested").Inc()
	}
	return out, replayed, nil
}

// RollbackInput describes a rollback request.
type RollbackInput struct {
	ApplicationID      uuid.UUID
	EnvironmentID      uuid.UUID
	TargetDeploymentID *uuid.UUID
	IdempotencyKey     string
	RequestHash        string
}

// Rollback creates a new QUEUED rollback deployment that restores a previous
// successful (RUNNING) release's immutable image, configuration and snapshot.
func (s *Service) Rollback(ctx context.Context, actorID uuid.UUID, in RollbackInput) (Deployment, bool, error) {
	if err := validateIdempotencyKey(in.IdempotencyKey); err != nil {
		return Deployment{}, false, err
	}
	var out Deployment
	replayed := false
	now := time.Now().UTC()
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		target, err := applications.LoadTarget(ctx, tx, in.ApplicationID)
		if err != nil {
			return mapAppErr(err)
		}
		if _, err := s.orgs.Authorize(ctx, target.OrganizationID, actorID, authz.DeploymentsCreate); err != nil {
			return err
		}
		envID := in.EnvironmentID
		if in.TargetDeploymentID != nil {
			var targetEnv uuid.UUID
			var targetStatus Status
			var targetApp uuid.UUID
			err := tx.QueryRow(ctx, `SELECT application_id, environment_id, status FROM deployments WHERE id = $1`, *in.TargetDeploymentID).Scan(&targetApp, &targetEnv, &targetStatus)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && targetApp != in.ApplicationID) {
				return apperr.Validation(map[string]string{"target_deployment_id": "does not reference a deployment of this application"})
			}
			if err != nil {
				return err
			}
			if targetStatus != StatusRunning {
				return apperr.Conflict("ROLLBACK_TARGET_NOT_RUNNING", "the rollback target is not a successful RUNNING release")
			}
			if envID == uuid.Nil {
				envID = targetEnv
			} else if envID != targetEnv {
				return apperr.Validation(map[string]string{"target_deployment_id": "belongs to a different environment than environment_id"})
			}
		}
		if envID == uuid.Nil {
			return apperr.Invalid("environment_id", "is required to select which environment to roll back")
		}
		if _, err := envSlugForProject(ctx, tx, envID, target.ProjectID); err != nil {
			return err
		}
		opID, existing, err := s.reserveOperation(ctx, tx, target.OrganizationID, "deployment.rollback", in.ApplicationID, in.IdempotencyKey, in.RequestHash)
		if err != nil {
			return mapAppErr(err)
		}
		if existing != nil {
			out, replayed = *existing, true
			return nil
		}
		var currentID *uuid.UUID
		var currentRel int64
		err = tx.QueryRow(ctx, `SELECT id, release_number FROM deployments
			WHERE application_id = $1 AND environment_id = $2 AND status = 'RUNNING'
			ORDER BY release_number DESC LIMIT 1`, in.ApplicationID, envID).Scan(&currentID, &currentRel)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var targetID uuid.UUID
		if in.TargetDeploymentID != nil {
			targetID = *in.TargetDeploymentID
			if currentID != nil && *currentID == targetID {
				return apperr.Conflict("NOTHING_TO_ROLLBACK", "the target release is already the current release")
			}
		} else {
			var t uuid.UUID
			err := tx.QueryRow(ctx, `SELECT id FROM deployments
				WHERE application_id = $1 AND environment_id = $2 AND status = 'RUNNING'
				AND ($3::uuid IS NULL OR id <> $3)
				ORDER BY release_number DESC LIMIT 1`, in.ApplicationID, envID, currentID).Scan(&t)
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.Conflict("NO_ROLLBACK_TARGET", "no previous successful release is available to roll back to")
			}
			if err != nil {
				return err
			}
			targetID = t
		}
		tgt, err := scanDeployment(tx.QueryRow(ctx, `SELECT `+depCols+` FROM deployments WHERE id = $1 AND application_id = $2 AND environment_id = $3`, targetID, in.ApplicationID, envID))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.Validation(map[string]string{"target_deployment_id": "does not reference a deployment in this application and environment"})
		}
		if err != nil {
			return err
		}
		if tgt.Status != StatusRunning || tgt.ImageDigest == "" {
			return apperr.Conflict("ROLLBACK_TARGET_NOT_RUNNING", "the rollback target is not a successful RUNNING release")
		}
		inflight, err := s.hasInflight(ctx, tx, in.ApplicationID, envID)
		if err != nil {
			return err
		}
		if inflight {
			return deploymentConflict()
		}
		release, err := nextReleaseNumber(ctx, tx, in.ApplicationID)
		if err != nil {
			return err
		}
		depID := uuid.New()
		_, err = tx.Exec(ctx, `INSERT INTO deployments
			(id, project_id, application_id, environment_id, release_number, kind, status, status_reason, branch, commit_sha, commit_message,
			 image_ref, image_digest, build_configuration, runtime_configuration, variables_snapshot, secrets_snapshot, secrets_snapshot_key_version,
			 source, desired_state, observed_state, rollback_of, supersedes_id, ingress_url, requested_by, requested_by_kind, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,'rollback','QUEUED','',$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,'{}','{}',$17,$18,$19,$20,'user',$21,$21)`,
			depID, tgt.ProjectID, tgt.ApplicationID, envID, release, tgt.Branch, tgt.CommitSHA, tgt.CommitMessage,
			tgt.ImageRef, tgt.ImageDigest, tgt.BuildConfiguration, tgt.RuntimeConfiguration, tgt.VariablesSnapshot, tgt.SecretsSnapshot, tgt.SecretsKeyVersion,
			tgt.Source, &tgt.ID, currentID, tgt.IngressURL, actorID, now)
		if err != nil {
			if database.IsUniqueViolation(err, "deployments_one_inflight_per_app_env") {
				return deploymentConflict()
			}
			return err
		}
		meta := map[string]any{"kind": "rollback", "environment_id": envID, "target_deployment_id": tgt.ID, "release_number": release}
		if currentID != nil {
			meta["supersedes_deployment_id"] = *currentID
		}
		if err := appendEvent(ctx, tx, depID, "deployment.rollback_requested", "rollback queued to release "+tgt.CommitSHA, meta); err != nil {
			return err
		}
		if _, err := events.Enqueue(ctx, tx, "deployment", depID, events.TypeDeploymentRequested, events.DeploymentPayload{
			DeploymentID: depID.String(), ApplicationID: in.ApplicationID.String(), EnvironmentID: envID.String(),
			Kind: "rollback", ReleaseNumber: release, Status: string(StatusQueued),
		}); err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, audit.Entry{
			OrganizationID: target.OrganizationID, ActorID: &actorID, Action: "deployment.rollback_requested", ResourceType: "deployment", ResourceID: &depID,
			Metadata: meta,
		}); err != nil {
			return err
		}
		if err := s.completeOperation(ctx, tx, opID, depID, 201); err != nil {
			return err
		}
		out, err = scanDeployment(tx.QueryRow(ctx, `SELECT `+depCols+` FROM deployments WHERE id = $1`, depID))
		return err
	})
	if err != nil {
		return Deployment{}, false, mapAppErr(err)
	}
	return out, replayed, nil
}

// CancelInput requests cancellation of an in-flight deployment.
type CancelInput struct {
	DeploymentID uuid.UUID
}

// Cancel flags an in-flight deployment for cancellation, records a
// deployment.cancelled outbox event for the worker cancel consumer, and
// refuses settled deployments.
func (s *Service) Cancel(ctx context.Context, actorID uuid.UUID, depID uuid.UUID) (Deployment, error) {
	orgID, err := s.deploymentOrg(ctx, s.pool, depID)
	if err != nil {
		return Deployment{}, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.DeploymentsCancel); err != nil {
		return Deployment{}, err
	}
	var out Deployment
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		dep, err := scanDeployment(tx.QueryRow(ctx, `SELECT `+depCols+` FROM deployments WHERE id = $1 FOR UPDATE`, depID))
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("deployment")
		}
		if err != nil {
			return err
		}
		if dep.Status.Settled() {
			return apperr.Conflict("DEPLOYMENT_NOT_CANCELLABLE", "deployment has already settled and cannot be cancelled")
		}
		if dep.CancelRequestedAt != nil {
			out = dep
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE deployments SET cancel_requested_at = now(), updated_at = now() WHERE id = $1`, depID)
		if err != nil {
			return err
		}
		if err := appendEvent(ctx, tx, depID, "deployment.cancel_requested", "cancellation requested", map[string]any{"status": string(dep.Status)}); err != nil {
			return err
		}
		if _, err := events.Enqueue(ctx, tx, "deployment", depID, events.TypeDeploymentCancelled, events.DeploymentPayload{
			DeploymentID: depID.String(), ApplicationID: dep.ApplicationID.String(), EnvironmentID: dep.EnvironmentID.String(),
			Kind: dep.Kind, ReleaseNumber: dep.ReleaseNumber, Status: string(dep.Status),
		}); err != nil {
			return err
		}
		if err := audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "deployment.cancel_requested", ResourceType: "deployment", ResourceID: &depID,
			Metadata: map[string]any{"status": string(dep.Status)},
		}); err != nil {
			return err
		}
		out, err = scanDeployment(tx.QueryRow(ctx, `SELECT `+depCols+` FROM deployments WHERE id = $1`, depID))
		return err
	})
	if err != nil {
		return Deployment{}, mapAppErr(err)
	}
	return out, nil
}

// deploymentOrg resolves the owning organization of a deployment.
func (s *Service) deploymentOrg(ctx context.Context, db database.DBTX, depID uuid.UUID) (uuid.UUID, error) {
	var orgID uuid.UUID
	err := db.QueryRow(ctx, `SELECT p.organization_id FROM deployments d
		JOIN applications a ON a.id = d.application_id JOIN projects p ON p.id = a.project_id WHERE d.id = $1`, depID).Scan(&orgID)
	if errors.Is(err, pgx.ErrNoRows) {
		return uuid.Nil, apperr.NotFound("deployment")
	}
	if err != nil {
		return uuid.Nil, apperr.Internal(err)
	}
	return orgID, nil
}

// GetRecord loads a deployment without authorization checks. Callers must have
// already authorized access (internal worker/reconciler/runtime only).
func (s *Service) GetRecord(ctx context.Context, depID uuid.UUID) (Deployment, error) {
	dep, err := scanDeployment(s.pool.QueryRow(ctx, `SELECT `+depCols+` FROM deployments WHERE id = $1`, depID))
	if errors.Is(err, pgx.ErrNoRows) {
		return Deployment{}, apperr.NotFound("deployment")
	}
	if err != nil {
		return Deployment{}, apperr.Internal(err)
	}
	return dep, nil
}

// Get returns a deployment after authorization.
func (s *Service) Get(ctx context.Context, depID, actorID uuid.UUID) (Deployment, error) {
	orgID, err := s.deploymentOrg(ctx, s.pool, depID)
	if err != nil {
		return Deployment{}, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.DeploymentsRead); err != nil {
		return Deployment{}, err
	}
	return s.GetRecord(ctx, depID)
}

// Cursor is a keyset position for deployment listing.
type Cursor struct {
	At time.Time
	ID uuid.UUID
}

// List returns deployments for an application (optionally filtered by
// environment), newest first. limit should be requestLimit+1; the handler
// trims and computes the next cursor.
func (s *Service) List(ctx context.Context, appID, actorID uuid.UUID, envID *uuid.UUID, limit int, cursor *Cursor) ([]Deployment, error) {
	if limit < 1 || limit > 500 {
		limit = 21
	}
	orgID, err := s.orgs.ProjectOrganizationByApplication(ctx, appID)
	if err != nil {
		return nil, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.DeploymentsRead); err != nil {
		return nil, err
	}
	q := `SELECT ` + depCols + ` FROM deployments WHERE application_id = $1`
	args := []any{appID}
	if envID != nil {
		q += ` AND environment_id = $2`
		args = append(args, *envID)
	}
	if cursor != nil {
		n := len(args)
		q += fmt.Sprintf(` AND (created_at, id) < ($%d, $%d)`, n+1, n+2)
		args = append(args, cursor.At, cursor.ID)
	}
	q += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args)+1)
	args = append(args, limit)
	rows, err := s.pool.Query(ctx, q, args...)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Deployment{}
	for rows.Next() {
		d, err := scanDeployment(rows)
		if err != nil {
			return nil, apperr.Internal(err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// Event is one deployment lifecycle event.
type Event struct {
	ID        uuid.UUID       `json:"id"`
	Seq       int64           `json:"seq"`
	Type      string          `json:"event_type"`
	Message   string          `json:"message"`
	Metadata  json.RawMessage `json:"metadata"`
	CreatedAt time.Time       `json:"created_at"`
}

// LogLine is one stored build/deploy log line.
type LogLine struct {
	ID        int64     `json:"id"`
	Stream    string    `json:"stream"`
	Message   string    `json:"message"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Service) authorizeRead(ctx context.Context, depID, actorID uuid.UUID) error {
	orgID, err := s.deploymentOrg(ctx, s.pool, depID)
	if err != nil {
		return err
	}
	_, err = s.orgs.Authorize(ctx, orgID, actorID, authz.DeploymentsRead)
	return err
}

// ListEvents returns events with seq > afterSeq in ascending order.
func (s *Service) ListEvents(ctx context.Context, depID, actorID uuid.UUID, afterSeq int64, limit int) ([]Event, error) {
	if err := s.authorizeRead(ctx, depID, actorID); err != nil {
		return nil, err
	}
	return s.listEventsInternal(ctx, depID, afterSeq, limit)
}

func (s *Service) listEventsInternal(ctx context.Context, depID uuid.UUID, afterSeq int64, limit int) ([]Event, error) {
	if limit < 1 || limit > 500 {
		limit = 200
	}
	rows, err := s.pool.Query(ctx, `SELECT id, seq, event_type, message, metadata, created_at
		FROM deployment_events WHERE deployment_id = $1 AND seq > $2 ORDER BY seq ASC LIMIT $3`, depID, afterSeq, limit)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		var meta []byte
		if err := rows.Scan(&e.ID, &e.Seq, &e.Type, &e.Message, &meta, &e.CreatedAt); err != nil {
			return nil, apperr.Internal(err)
		}
		e.Metadata = rawOrEmpty(meta)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// ListLogs returns stored log lines with id > afterID in ascending order. When
// tail > 0 and afterID == 0, only the most recent tail lines are returned.
func (s *Service) ListLogs(ctx context.Context, depID, actorID uuid.UUID, afterID int64, tail, limit int) ([]LogLine, error) {
	if err := s.authorizeRead(ctx, depID, actorID); err != nil {
		return nil, err
	}
	return s.listLogsInternal(ctx, depID, afterID, tail, limit)
}

func (s *Service) listLogsInternal(ctx context.Context, depID uuid.UUID, afterID int64, tail, limit int) ([]LogLine, error) {
	if limit < 1 || limit > 2000 {
		limit = 500
	}
	var (
		rows pgx.Rows
		err  error
	)
	if afterID == 0 && tail > 0 {
		if tail > 2000 {
			tail = 2000
		}
		rows, err = s.pool.Query(ctx, `SELECT id, stream, message, created_at FROM (
				SELECT id, stream, message, created_at FROM deployment_logs WHERE deployment_id = $1 ORDER BY id DESC LIMIT $2
			) recent ORDER BY id ASC`, depID, tail)
	} else {
		rows, err = s.pool.Query(ctx, `SELECT id, stream, message, created_at FROM deployment_logs
			WHERE deployment_id = $1 AND id > $2 ORDER BY id ASC LIMIT $3`, depID, afterID, limit)
	}
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []LogLine{}
	for rows.Next() {
		var l LogLine
		if err := rows.Scan(&l.ID, &l.Stream, &l.Message, &l.CreatedAt); err != nil {
			return nil, apperr.Internal(err)
		}
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// FailureSummary is a compact failed-deployment row for the operations view.
type FailureSummary struct {
	DeploymentID  uuid.UUID  `json:"deployment_id"`
	ApplicationID uuid.UUID  `json:"application_id"`
	Application   string     `json:"application"`
	Environment   string     `json:"environment"`
	StatusReason  string     `json:"status_reason"`
	CompletedAt   *time.Time `json:"completed_at"`
}

// ComponentHealth summarizes worker heartbeats for an operator view.
type ComponentHealth struct {
	Component string     `json:"component"`
	Instances int        `json:"instances"`
	Alive     int        `json:"alive"`
	Stale     int        `json:"stale"`
	LastSeen  *time.Time `json:"last_seen"`
	Processed int64      `json:"processed_jobs"`
}

// OperationsOverview is the organization-scoped operations summary.
type OperationsOverview struct {
	ActiveDeployments  int               `json:"active_deployments"`
	StuckDeployments   int               `json:"stuck_deployments"`
	Deployments24h     map[string]int64  `json:"deployments_24h_by_status"`
	AvgDurationSeconds *float64          `json:"avg_success_duration_seconds"`
	RecentFailures     []FailureSummary  `json:"recent_failures"`
	Components         []ComponentHealth `json:"components"`
	OutboxPending      int64             `json:"outbox_pending"`
	OutboxOldestAt     *time.Time        `json:"outbox_oldest_at"`
}

// Operations returns an org-scoped operational summary for admins. Component
// heartbeats and outbox depth are platform-level signals (no tenant content).
func (s *Service) Operations(ctx context.Context, orgID, actorID uuid.UUID, staleAfter time.Duration) (OperationsOverview, error) {
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.OperationsRead); err != nil {
		return OperationsOverview{}, err
	}
	ov := OperationsOverview{Deployments24h: map[string]int64{}, RecentFailures: []FailureSummary{}, Components: []ComponentHealth{}}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE status NOT IN ('RUNNING','FAILED','CANCELLED','ROLLED_BACK')),
			count(*) FILTER (WHERE status NOT IN ('RUNNING','FAILED','CANCELLED','ROLLED_BACK') AND updated_at < now() - make_interval(secs => $2))
		FROM deployments d JOIN applications a ON a.id = d.application_id JOIN projects p ON p.id = a.project_id
		WHERE p.organization_id = $1`, orgID, staleAfter.Seconds()).Scan(&ov.ActiveDeployments, &ov.StuckDeployments); err != nil {
		return ov, apperr.Internal(err)
	}
	var statusJSON []byte
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(json_object_agg(status, cnt), '{}'::json) FROM (
			SELECT d.status, count(*) AS cnt FROM deployments d
			JOIN applications a ON a.id = d.application_id JOIN projects p ON p.id = a.project_id
			WHERE p.organization_id = $1 AND d.created_at > now() - interval '24 hours' GROUP BY d.status) q`, orgID).Scan(&statusJSON); err != nil {
		return ov, apperr.Internal(err)
	}
	_ = json.Unmarshal(statusJSON, &ov.Deployments24h)
	if err := s.pool.QueryRow(ctx, `SELECT avg(EXTRACT(EPOCH FROM (d.completed_at - d.created_at)))::float8 FROM deployments d
		JOIN applications a ON a.id = d.application_id JOIN projects p ON p.id = a.project_id
		WHERE p.organization_id = $1 AND d.status = 'RUNNING' AND d.completed_at IS NOT NULL AND d.created_at > now() - interval '7 days'`, orgID).Scan(&ov.AvgDurationSeconds); err != nil {
		return ov, apperr.Internal(err)
	}
	rows, err := s.pool.Query(ctx, `SELECT d.id, d.application_id, a.name, e.slug, d.status_reason, d.completed_at
		FROM deployments d JOIN applications a ON a.id = d.application_id JOIN projects p ON p.id = a.project_id
		JOIN environments e ON e.id = d.environment_id
		WHERE p.organization_id = $1 AND d.status = 'FAILED' ORDER BY d.completed_at DESC NULLS LAST, d.id DESC LIMIT 10`, orgID)
	if err != nil {
		return ov, apperr.Internal(err)
	}
	for rows.Next() {
		var f FailureSummary
		if err := rows.Scan(&f.DeploymentID, &f.ApplicationID, &f.Application, &f.Environment, &f.StatusReason, &f.CompletedAt); err != nil {
			rows.Close()
			return ov, apperr.Internal(err)
		}
		ov.RecentFailures = append(ov.RecentFailures, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return ov, apperr.Internal(err)
	}
	crows, err := s.pool.Query(ctx, `SELECT component, count(*), count(*) FILTER (WHERE last_heartbeat_at > now() - make_interval(secs => $1)),
			max(last_heartbeat_at), COALESCE(sum(processed_jobs), 0)::bigint
		FROM worker_heartbeats GROUP BY component ORDER BY component`, staleAfter.Seconds())
	if err != nil {
		return ov, apperr.Internal(err)
	}
	for crows.Next() {
		var c ComponentHealth
		if err := crows.Scan(&c.Component, &c.Instances, &c.Alive, &c.LastSeen, &c.Processed); err != nil {
			crows.Close()
			return ov, apperr.Internal(err)
		}
		c.Stale = c.Instances - c.Alive
		ov.Components = append(ov.Components, c)
	}
	crows.Close()
	if err := crows.Err(); err != nil {
		return ov, apperr.Internal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*), min(created_at) FROM outbox_events WHERE published_at IS NULL`).Scan(&ov.OutboxPending, &ov.OutboxOldestAt); err != nil {
		return ov, apperr.Internal(err)
	}
	return ov, nil
}

func mapAppErr(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := apperr.As(err); ok {
		return err
	}
	return apperr.Internal(err)
}
