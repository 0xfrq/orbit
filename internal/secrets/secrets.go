// Package secrets manages environment-scoped variables and secrets. Secret
// values are encrypted at rest with AES-256-GCM (AAD bound to environment ID
// and variable name) and are never returned by the API after submission.
package secrets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/audit"
	"github.com/orbit-platform/orbit/internal/authz"
	"github.com/orbit-platform/orbit/internal/organizations"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/security"
)

var nameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,127}$`)

// Entry is metadata for a stored variable or secret; values are never exposed.
type Entry struct {
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Snapshot is the decrypted runtime configuration captured into a deployment
// revision. Plaintext snapshots must be encrypted before persistence and never
// logged.
type Snapshot struct {
	Variables map[string]string `json:"variables"`
	Secrets   map[string]string `json:"secrets"`
}

type Service struct {
	pool   *pgxpool.Pool
	orgs   *organizations.Service
	cipher *security.Cipher
	logger *slog.Logger
}

func NewService(pool *pgxpool.Pool, orgs *organizations.Service, cipher *security.Cipher, logger *slog.Logger) *Service {
	return &Service{pool: pool, orgs: orgs, cipher: cipher, logger: logger}
}

func aad(envID uuid.UUID, name string) []byte {
	return []byte("orbit:env:" + envID.String() + ":" + name)
}

func (s *Service) envOrg(ctx context.Context, envID uuid.UUID) (uuid.UUID, error) {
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

// List returns variable and secret names for an environment.
func (s *Service) List(ctx context.Context, envID, actorID uuid.UUID) ([]Entry, error) {
	orgID, err := s.envOrg(ctx, envID)
	if err != nil {
		return nil, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.EnvironmentRead); err != nil {
		return nil, err
	}
	return list(ctx, s.pool, envID)
}

type queryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func list(ctx context.Context, q queryer, envID uuid.UUID) ([]Entry, error) {
	rows, err := q.Query(ctx, `SELECT name, 'variable', created_at, updated_at FROM environment_variables WHERE environment_id = $1
		UNION ALL
		SELECT secret_name, 'secret', created_at, updated_at FROM environment_secrets WHERE environment_id = $1`, envID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.Name, &e.Kind, &e.CreatedAt, &e.UpdatedAt); err != nil {
			return nil, apperr.Internal(err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Kind < out[j].Kind
	})
	return out, nil
}

// Put upserts plain variables and encrypted secrets. A name cannot be both a
// variable and a secret; re-typing requires DELETE first.
func (s *Service) Put(ctx context.Context, envID, actorID uuid.UUID, vars, secs map[string]string) ([]Entry, error) {
	orgID, err := s.envOrg(ctx, envID)
	if err != nil {
		return nil, err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.EnvironmentWrite); err != nil {
		return nil, err
	}
	if len(vars)+len(secs) == 0 {
		return nil, apperr.Invalid("variables", "at least one variable or secret is required")
	}
	if len(vars)+len(secs) > 200 {
		return nil, apperr.Invalid("variables", "at most 200 entries may be written per request")
	}
	for name, val := range vars {
		if !nameRe.MatchString(name) {
			return nil, apperr.Invalid("variables."+name, "name must match ^[A-Z][A-Z0-9_]{0,127}$")
		}
		if len(val) > 16384 {
			return nil, apperr.Invalid("variables."+name, "value must be at most 16384 bytes")
		}
	}
	for name, val := range secs {
		if !nameRe.MatchString(name) {
			return nil, apperr.Invalid("secrets."+name, "name must match ^[A-Z][A-Z0-9_]{0,127}$")
		}
		if len(val) > 16384 {
			return nil, apperr.Invalid("secrets."+name, "value must be at most 16384 bytes")
		}
		if _, overlap := vars[name]; overlap {
			return nil, apperr.Invalid("secrets."+name, "cannot be set as both a variable and a secret")
		}
	}

	var out []Entry
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Serialize configuration mutations for this environment.
		if _, err := tx.Exec(ctx, `SELECT 1 FROM environments WHERE id = $1 FOR UPDATE`, envID); err != nil {
			return err
		}
		for name, val := range vars {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_secrets WHERE environment_id = $1 AND secret_name = $2)`, envID, name).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return apperr.Conflict("VARIABLE_KIND_CONFLICT", name+" already exists as a secret; delete it before re-creating it as a variable")
			}
			if _, err := tx.Exec(ctx, `INSERT INTO environment_variables (environment_id, name, value) VALUES ($1, $2, $3)
				ON CONFLICT (environment_id, name) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, envID, name, val); err != nil {
				return err
			}
		}
		for name, val := range secs {
			var exists bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_variables WHERE environment_id = $1 AND name = $2)`, envID, name).Scan(&exists); err != nil {
				return err
			}
			if exists {
				return apperr.Conflict("VARIABLE_KIND_CONFLICT", name+" already exists as a variable; delete it before re-creating it as a secret")
			}
			ct, ver, err := s.cipher.Encrypt([]byte(val), aad(envID, name))
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO environment_secrets (environment_id, secret_name, encrypted_value, key_version)
				VALUES ($1, $2, $3, $4)
				ON CONFLICT (environment_id, secret_name) DO UPDATE SET encrypted_value = EXCLUDED.encrypted_value, key_version = EXCLUDED.key_version, updated_at = now()`,
				envID, name, ct, ver); err != nil {
				return err
			}
		}
		names := make([]string, 0, len(vars)+len(secs))
		for k := range vars {
			names = append(names, k)
		}
		for k := range secs {
			names = append(names, k)
		}
		sort.Strings(names)
		// Audit names only, never values.
		if err := audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "environment.variables.put", ResourceType: "environment", ResourceID: &envID,
			Metadata: map[string]any{"names": names, "count": len(names)},
		}); err != nil {
			return err
		}
		out, err = list(ctx, tx, envID)
		return err
	})
	if err != nil {
		if _, ok := apperr.As(err); ok {
			return nil, err
		}
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// Delete removes a variable or secret by name.
func (s *Service) Delete(ctx context.Context, envID, actorID uuid.UUID, name string) error {
	if !nameRe.MatchString(name) {
		return apperr.NotFound("variable")
	}
	orgID, err := s.envOrg(ctx, envID)
	if err != nil {
		return err
	}
	if _, err := s.orgs.Authorize(ctx, orgID, actorID, authz.EnvironmentWrite); err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT 1 FROM environments WHERE id = $1 FOR UPDATE`, envID); err != nil {
			return err
		}
		tagV, err := tx.Exec(ctx, `DELETE FROM environment_variables WHERE environment_id = $1 AND name = $2`, envID, name)
		if err != nil {
			return err
		}
		tagS, err := tx.Exec(ctx, `DELETE FROM environment_secrets WHERE environment_id = $1 AND secret_name = $2`, envID, name)
		if err != nil {
			return err
		}
		if tagV.RowsAffected()+tagS.RowsAffected() == 0 {
			return apperr.NotFound("variable")
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "environment.variables.delete", ResourceType: "environment", ResourceID: &envID,
			Metadata: map[string]any{"name": name},
		})
	})
	if err != nil {
		if _, ok := apperr.As(err); ok {
			return err
		}
		return apperr.Internal(err)
	}
	return nil
}

// ResolveForSnapshot decrypts all configuration for an environment inside the
// caller's transaction so deployment creation captures a consistent view.
func (s *Service) ResolveForSnapshot(ctx context.Context, tx pgx.Tx, envID uuid.UUID) (Snapshot, error) {
	snap := Snapshot{Variables: map[string]string{}, Secrets: map[string]string{}}
	rows, err := tx.Query(ctx, `SELECT name, value FROM environment_variables WHERE environment_id = $1`, envID)
	if err != nil {
		return snap, err
	}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			rows.Close()
			return snap, err
		}
		snap.Variables[k] = v
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return snap, err
	}
	rows, err = tx.Query(ctx, `SELECT secret_name, encrypted_value, key_version FROM environment_secrets WHERE environment_id = $1`, envID)
	if err != nil {
		return snap, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		var ct []byte
		var ver int
		if err := rows.Scan(&name, &ct, &ver); err != nil {
			return snap, err
		}
		plain, err := s.cipher.Decrypt(ct, ver, aad(envID, name))
		if err != nil {
			return snap, errors.New("failed to decrypt an environment secret")
		}
		snap.Secrets[name] = string(plain)
	}
	return snap, rows.Err()
}

// EnvID returns envID as formatted text; helper for audit metadata.
func EnvID(envID uuid.UUID) string { return fmt.Sprintf("%s", envID) }
