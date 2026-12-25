// Package organizations owns organizations, team membership and the RBAC
// authorization boundary used by every tenant-scoped domain.
package organizations

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/audit"
	"github.com/orbit-platform/orbit/internal/authz"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/database"
	"github.com/orbit-platform/orbit/internal/platform/slug"
)

type Organization struct {
	ID        uuid.UUID  `json:"id"`
	Name      string     `json:"name"`
	Slug      string     `json:"slug"`
	Role      authz.Role `json:"role"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
}

type Member struct {
	UserID      uuid.UUID  `json:"user_id"`
	Email       string     `json:"email"`
	DisplayName string     `json:"display_name"`
	Role        authz.Role `json:"role"`
	CreatedAt   time.Time  `json:"created_at"`
}

type Service struct {
	pool *pgxpool.Pool
}

func NewService(pool *pgxpool.Pool) *Service { return &Service{pool: pool} }

// Role returns the caller's role, or NOT_FOUND when the caller is not a member.
// Non-members learn nothing about whether the organization exists.
func (s *Service) Role(ctx context.Context, orgID, userID uuid.UUID) (authz.Role, error) {
	var role string
	err := s.pool.QueryRow(ctx, `SELECT role FROM organization_members WHERE organization_id = $1 AND user_id = $2`, orgID, userID).Scan(&role)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", apperr.NotFound("organization")
	}
	if err != nil {
		return "", apperr.Internal(err)
	}
	return authz.Role(role), nil
}

// Authorize enforces membership and a required permission. Every handler or
// service acting on an organization resource must call this first.
func (s *Service) Authorize(ctx context.Context, orgID, userID uuid.UUID, action authz.Action) (authz.Role, error) {
	role, err := s.Role(ctx, orgID, userID)
	if err != nil {
		return "", err
	}
	if err := authz.Require(role, action); err != nil {
		return role, err
	}
	return role, nil
}

func validateName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if n := len([]rune(name)); n < 1 || n > 100 {
		return "", apperr.Invalid("name", "must be between 1 and 100 characters")
	}
	return name, nil
}

// Create makes an organization owned by actorID. Slugs are derived from the
// name and retried with a random suffix on the rare collision.
func (s *Service) Create(ctx context.Context, actorID uuid.UUID, name string) (Organization, error) {
	name, err := validateName(name)
	if err != nil {
		return Organization{}, err
	}
	base := slug.From(name, "org")
	var out Organization
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		candidate := base
		found := false
		for i := 0; i < 6; i++ {
			err := tx.QueryRow(ctx, `INSERT INTO organizations (name, slug) VALUES ($1, $2)
				ON CONFLICT (slug) DO NOTHING RETURNING id, name, slug, created_at, updated_at`, name, candidate).
				Scan(&out.ID, &out.Name, &out.Slug, &out.CreatedAt, &out.UpdatedAt)
			if err == nil {
				found = true
				break
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return apperr.Internal(err)
			}
			candidate = slug.Suffix(base)
		}
		if !found {
			return apperr.Internal(errors.New("could not allocate unique organization slug"))
		}
		out.Role = authz.RoleOwner
		if _, err := tx.Exec(ctx, `INSERT INTO organization_members (organization_id, user_id, role) VALUES ($1, $2, 'owner')`, out.ID, actorID); err != nil {
			return apperr.Internal(err)
		}
		if err := audit.Record(ctx, tx, audit.Entry{
			OrganizationID: out.ID, ActorID: &actorID, Action: "organization.created", ResourceType: "organization", ResourceID: &out.ID,
			Metadata: map[string]any{"name": out.Name, "slug": out.Slug},
		}); err != nil {
			return apperr.Internal(err)
		}
		return nil
	})
	if err != nil {
		return Organization{}, err
	}
	return out, nil
}

// ProjectOrganization resolves the owning organization of a project. It
// returns NOT_FOUND when the project does not exist; callers authorize
// membership separately.
func (s *Service) ProjectOrganization(ctx context.Context, projectID uuid.UUID) (uuid.UUID, error) {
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

// ProjectOrganizationByApplication resolves the owning organization of an
// application. It returns NOT_FOUND when the application does not exist.
func (s *Service) ProjectOrganizationByApplication(ctx context.Context, appID uuid.UUID) (uuid.UUID, error) {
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

// List returns organizations the caller belongs to.
func (s *Service) List(ctx context.Context, userID uuid.UUID) ([]Organization, error) {
	rows, err := s.pool.Query(ctx, `SELECT o.id, o.name, o.slug, m.role, o.created_at, o.updated_at
		FROM organization_members m JOIN organizations o ON o.id = m.organization_id
		WHERE m.user_id = $1 ORDER BY o.created_at ASC, o.id ASC`, userID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Organization{}
	for rows.Next() {
		var o Organization
		if err := rows.Scan(&o.ID, &o.Name, &o.Slug, &o.Role, &o.CreatedAt, &o.UpdatedAt); err != nil {
			return nil, apperr.Internal(err)
		}
		out = append(out, o)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// Get loads one organization the caller can read.
func (s *Service) Get(ctx context.Context, actorID, orgID uuid.UUID) (Organization, error) {
	if _, err := s.Authorize(ctx, orgID, actorID, authz.OrgRead); err != nil {
		return Organization{}, err
	}
	return s.load(ctx, orgID)
}

func (s *Service) load(ctx context.Context, orgID uuid.UUID) (Organization, error) {
	var o Organization
	err := s.pool.QueryRow(ctx, `SELECT id, name, slug, created_at, updated_at FROM organizations WHERE id = $1`, orgID).
		Scan(&o.ID, &o.Name, &o.Slug, &o.CreatedAt, &o.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Organization{}, apperr.NotFound("organization")
	}
	if err != nil {
		return Organization{}, apperr.Internal(err)
	}
	return o, nil
}

// Update renames an organization. Slugs are immutable so existing references
// stay valid.
func (s *Service) Update(ctx context.Context, actorID, orgID uuid.UUID, name string) (Organization, error) {
	role, err := s.Authorize(ctx, orgID, actorID, authz.OrgUpdate)
	if err != nil {
		return Organization{}, err
	}
	name, err = validateName(name)
	if err != nil {
		return Organization{}, err
	}
	var out Organization
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `UPDATE organizations SET name = $2, updated_at = now() WHERE id = $1
			RETURNING id, name, slug, created_at, updated_at`, orgID, name).
			Scan(&out.ID, &out.Name, &out.Slug, &out.CreatedAt, &out.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("organization")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "organization.updated", ResourceType: "organization", ResourceID: &orgID,
			Metadata: map[string]any{"name": name, "actor_role": string(role)},
		})
	})
	if err != nil {
		return Organization{}, err
	}
	out.Role = role
	return out, nil
}

// ListMembers returns organization members ordered by join time.
func (s *Service) ListMembers(ctx context.Context, actorID, orgID uuid.UUID) ([]Member, error) {
	if _, err := s.Authorize(ctx, orgID, actorID, authz.MembersRead); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT m.user_id, u.email, u.display_name, m.role, m.created_at
		FROM organization_members m JOIN users u ON u.id = m.user_id
		WHERE m.organization_id = $1 AND u.deleted_at IS NULL
		ORDER BY m.created_at ASC, m.user_id ASC`, orgID)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	defer rows.Close()
	out := []Member{}
	for rows.Next() {
		var m Member
		var role string
		if err := rows.Scan(&m.UserID, &m.Email, &m.DisplayName, &role, &m.CreatedAt); err != nil {
			return nil, apperr.Internal(err)
		}
		m.Role = authz.Role(role)
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, apperr.Internal(err)
	}
	return out, nil
}

// canManage enforces the role hierarchy on membership mutations: admins may
// only manage developer/viewer members and cannot grant admin or owner; owners
// manage everyone. Nobody may remove or demote the last owner.
func canManage(actor, target authz.Role) bool {
	if actor == authz.RoleOwner {
		return true
	}
	if actor == authz.RoleAdmin {
		return target == authz.RoleDeveloper || target == authz.RoleViewer
	}
	return false
}

// Invite adds an existing registered user to the organization by email.
func (s *Service) Invite(ctx context.Context, actorID, orgID uuid.UUID, email string, role authz.Role) (Member, error) {
	actorRole, err := s.Authorize(ctx, orgID, actorID, authz.MembersInvite)
	if err != nil {
		return Member{}, err
	}
	if !role.Valid() {
		return Member{}, apperr.Invalid("role", "must be one of owner, admin, developer, viewer")
	}
	if !canManage(actorRole, role) || (actorRole == authz.RoleAdmin && role == authz.RoleAdmin) {
		return Member{}, apperr.Forbidden("your role cannot grant " + string(role))
	}
	email = strings.ToLower(strings.TrimSpace(email))
	var out Member
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var userID uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM users WHERE email = $1 AND deleted_at IS NULL`, email).Scan(&userID)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.Conflict("USER_NOT_FOUND", "no registered Orbit user has that email address")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		_, err = tx.Exec(ctx, `INSERT INTO organization_members (organization_id, user_id, role) VALUES ($1, $2, $3)`, orgID, userID, string(role))
		if database.IsUniqueViolation(err, "organization_members_pkey") {
			return apperr.Conflict("ALREADY_MEMBER", "user is already a member of this organization")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		out.UserID = userID
		out.Role = role
		if err := tx.QueryRow(ctx, `SELECT email, display_name, created_at FROM users WHERE id = $1`, userID).Scan(&out.Email, &out.DisplayName, &out.CreatedAt); err != nil {
			return apperr.Internal(err)
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "member.invited", ResourceType: "organization_member", ResourceID: &userID,
			Metadata: map[string]any{"role": string(role)},
		})
	})
	if err != nil {
		return Member{}, err
	}
	return out, nil
}

// UpdateMemberRole changes a member's role while preserving at least one owner.
func (s *Service) UpdateMemberRole(ctx context.Context, actorID, orgID, targetID uuid.UUID, newRole authz.Role) (Member, error) {
	actorRole, err := s.Authorize(ctx, orgID, actorID, authz.MembersUpdate)
	if err != nil {
		return Member{}, err
	}
	if !newRole.Valid() {
		return Member{}, apperr.Invalid("role", "must be one of owner, admin, developer, viewer")
	}
	var out Member
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var current string
		err := tx.QueryRow(ctx, `SELECT role FROM organization_members WHERE organization_id = $1 AND user_id = $2 FOR UPDATE`, orgID, targetID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("member")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		targetRole := authz.Role(current)
		if !canManage(actorRole, targetRole) || (actorRole == authz.RoleAdmin && newRole == authz.RoleAdmin) || (actorRole == authz.RoleAdmin && newRole == authz.RoleOwner) {
			return apperr.Forbidden("your role cannot modify this member")
		}
		if targetRole == authz.RoleOwner && newRole != authz.RoleOwner {
			if err := ensureAnotherOwner(ctx, tx, orgID, targetID); err != nil {
				return err
			}
		}
		if targetRole == newRole {
			// no-op, still return current member
		} else if _, err := tx.Exec(ctx, `UPDATE organization_members SET role = $3, updated_at = now()
			WHERE organization_id = $1 AND user_id = $2`, orgID, targetID, string(newRole)); err != nil {
			return apperr.Internal(err)
		}
		if err := tx.QueryRow(ctx, `SELECT m.user_id, u.email, u.display_name, m.role, m.created_at
			FROM organization_members m JOIN users u ON u.id = m.user_id
			WHERE m.organization_id = $1 AND m.user_id = $2`, orgID, targetID).
			Scan(&out.UserID, &out.Email, &out.DisplayName, &out.Role, &out.CreatedAt); err != nil {
			return apperr.Internal(err)
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "member.role_updated", ResourceType: "organization_member", ResourceID: &targetID,
			Metadata: map[string]any{"from": current, "to": string(newRole)},
		})
	})
	if err != nil {
		return Member{}, err
	}
	return out, nil
}

// RemoveMember removes a member, refusing to remove the last owner.
func (s *Service) RemoveMember(ctx context.Context, actorID, orgID, targetID uuid.UUID) error {
	actorRole, err := s.Authorize(ctx, orgID, actorID, authz.MembersRemove)
	if err != nil {
		return err
	}
	return database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var current string
		err := tx.QueryRow(ctx, `SELECT role FROM organization_members WHERE organization_id = $1 AND user_id = $2 FOR UPDATE`, orgID, targetID).Scan(&current)
		if errors.Is(err, pgx.ErrNoRows) {
			return apperr.NotFound("member")
		}
		if err != nil {
			return apperr.Internal(err)
		}
		if !canManage(actorRole, authz.Role(current)) {
			return apperr.Forbidden("your role cannot remove this member")
		}
		if authz.Role(current) == authz.RoleOwner {
			if err := ensureAnotherOwner(ctx, tx, orgID, targetID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM organization_members WHERE organization_id = $1 AND user_id = $2`, orgID, targetID); err != nil {
			return apperr.Internal(err)
		}
		return audit.Record(ctx, tx, audit.Entry{
			OrganizationID: orgID, ActorID: &actorID, Action: "member.removed", ResourceType: "organization_member", ResourceID: &targetID,
			Metadata: map[string]any{"previous_role": current},
		})
	})
}

func ensureAnotherOwner(ctx context.Context, tx pgx.Tx, orgID, excluding uuid.UUID) error {
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM organization_members WHERE organization_id = $1 AND role = 'owner' AND user_id <> $2`, orgID, excluding).Scan(&count); err != nil {
		return apperr.Internal(err)
	}
	if count == 0 {
		return apperr.Conflict("LAST_OWNER", "an organization must keep at least one owner")
	}
	return nil
}
