// Package identity owns accounts, Argon2id credentials, JWT access tokens and
// rotating opaque refresh sessions. It also provisions each new user's first
// organization transactionally so a fresh account can create a project.
package identity

import (
	"context"
	"encoding/json"
	"errors"
	"net/mail"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/orbit-platform/orbit/internal/audit"
	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/database"
	"github.com/orbit-platform/orbit/internal/platform/security"
	"github.com/orbit-platform/orbit/internal/platform/slug"
)

type User struct {
	ID              uuid.UUID  `json:"id"`
	Email           string     `json:"email"`
	DisplayName     string     `json:"display_name"`
	EmailVerifiedAt *time.Time `json:"email_verified_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	passwordHash    string
}

type OrganizationRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Slug string    `json:"slug"`
	Role string    `json:"role"`
}

type Profile struct {
	User
	Organizations []OrganizationRef `json:"organizations"`
}

// AuthResult is returned by register, login and refresh. RefreshToken is only
// serialized for CLI clients, which cannot use HttpOnly cookies.
type AuthResult struct {
	User             User             `json:"user"`
	Organization     *OrganizationRef `json:"organization,omitempty"`
	AccessToken      string           `json:"access_token"`
	TokenType        string           `json:"token_type"`
	ExpiresIn        int              `json:"expires_in"`
	RefreshToken     string           `json:"refresh_token,omitempty"`
	RefreshExpiresAt time.Time        `json:"refresh_expires_at"`
}

// SessionMeta is non-sensitive device information stored with a session.
type SessionMeta struct {
	UserAgent string
	IP        string
}

type Service struct {
	pool       *pgxpool.Pool
	hasher     *security.PasswordHasher
	tokens     *security.TokenIssuer
	refreshTTL time.Duration
	dummyHash  string
	now        func() time.Time
}

// NewService builds the identity service. hasher/tokens are injected so tests
// can use cheap parameters and deterministic keys.
func NewService(pool *pgxpool.Pool, hasher *security.PasswordHasher, tokens *security.TokenIssuer, refreshTTL time.Duration) (*Service, error) {
	dummy, err := hasher.Hash("orbit-timing-equalization-dummy-password")
	if err != nil {
		return nil, err
	}
	return &Service{pool: pool, hasher: hasher, tokens: tokens, refreshTTL: refreshTTL, dummyHash: dummy, now: time.Now}, nil
}

func normalizeEmail(raw string) (string, error) {
	email := strings.ToLower(strings.TrimSpace(raw))
	addr, err := mail.ParseAddress(email)
	if err != nil || addr.Address != email || !strings.Contains(email, ".") || strings.ContainsAny(email, " <>()") {
		return "", apperr.Invalid("email", "must be a valid email address")
	}
	return email, nil
}

func validatePassword(password string) error {
	if len(password) < 12 || len(password) > 128 {
		return apperr.Invalid("password", "must be between 12 and 128 characters")
	}
	return nil
}

// Register creates a user and their first organization in one transaction.
func (s *Service) Register(ctx context.Context, email, password, displayName string, meta SessionMeta) (AuthResult, error) {
	normalized, err := normalizeEmail(email)
	if err != nil {
		return AuthResult{}, err
	}
	if err := validatePassword(password); err != nil {
		return AuthResult{}, err
	}
	displayName = strings.TrimSpace(displayName)
	if len(displayName) < 1 || len(displayName) > 100 {
		return AuthResult{}, apperr.Invalid("display_name", "must be between 1 and 100 characters")
	}
	hash, err := s.hasher.Hash(password)
	if err != nil {
		return AuthResult{}, apperr.Internal(err)
	}

	var user User
	var org OrganizationRef
	var refreshRaw string
	var refreshExpires time.Time

	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx, `INSERT INTO users (email, password_hash, display_name)
			VALUES ($1, $2, $3)
			RETURNING id, email, display_name, password_hash, email_verified_at, created_at, updated_at`,
			normalized, hash, displayName)
		if err := row.Scan(&user.ID, &user.Email, &user.DisplayName, &user.passwordHash, &user.EmailVerifiedAt, &user.CreatedAt, &user.UpdatedAt); err != nil {
			if database.IsUniqueViolation(err, "users_email_active_unique") {
				return apperr.Conflict("EMAIL_TAKEN", "an account with this email already exists")
			}
			return apperr.Internal(err)
		}
		orgName := displayName + "'s workspace"
		if len(orgName) > 100 {
			orgName = orgName[:100]
		}
		base := slug.From(displayName, "workspace")
		candidate := base
		for i := 0; i < 6; i++ {
			err := tx.QueryRow(ctx, `INSERT INTO organizations (name, slug) VALUES ($1, $2)
				ON CONFLICT (slug) DO NOTHING RETURNING id, name, slug`, orgName, candidate).
				Scan(&org.ID, &org.Name, &org.Slug)
			if err == nil {
				break
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return apperr.Internal(err)
			}
			candidate = slug.Suffix(base)
		}
		if org.ID == uuid.Nil {
			return apperr.Internal(errors.New("could not allocate a unique organization slug"))
		}
		org.Role = "owner"
		if _, err := tx.Exec(ctx, `INSERT INTO organization_members (organization_id, user_id, role) VALUES ($1, $2, 'owner')`, org.ID, user.ID); err != nil {
			return apperr.Internal(err)
		}
		if err := audit.Record(ctx, tx, audit.Entry{
			OrganizationID: org.ID, ActorID: &user.ID, Action: "auth.register", ResourceType: "user", ResourceID: &user.ID,
			Metadata: map[string]any{"organization_slug": org.Slug},
		}); err != nil {
			return apperr.Internal(err)
		}
		refreshRaw, refreshExpires, err = s.insertSession(ctx, tx, user.ID, uuid.New(), nil, meta)
		return err
	})
	if err != nil {
		return AuthResult{}, err
	}
	access, err := s.tokens.Issue(user.ID)
	if err != nil {
		return AuthResult{}, apperr.Internal(err)
	}
	return AuthResult{
		User: user, Organization: &org, AccessToken: access.Token, TokenType: "Bearer",
		ExpiresIn: int(time.Until(access.ExpiresAt).Seconds()), RefreshToken: refreshRaw, RefreshExpiresAt: refreshExpires,
	}, nil
}

// Login verifies credentials. Unknown emails still incur an Argon2id check so
// the response time does not reveal whether an account exists.
func (s *Service) Login(ctx context.Context, email, password string, meta SessionMeta) (AuthResult, error) {
	normalized := strings.ToLower(strings.TrimSpace(email))
	var user User
	err := s.pool.QueryRow(ctx, `SELECT id, email, display_name, password_hash, email_verified_at, created_at, updated_at
		FROM users WHERE email = $1 AND deleted_at IS NULL`, normalized).
		Scan(&user.ID, &user.Email, &user.DisplayName, &user.passwordHash, &user.EmailVerifiedAt, &user.CreatedAt, &user.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = s.hasher.Verify(password, s.dummyHash)
		return AuthResult{}, invalidCredentials()
	}
	if err != nil {
		return AuthResult{}, apperr.Internal(err)
	}
	if err := s.hasher.Verify(password, user.passwordHash); err != nil {
		return AuthResult{}, invalidCredentials()
	}

	var raw string
	var expires time.Time
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var txErr error
		raw, expires, txErr = s.insertSession(ctx, tx, user.ID, uuid.New(), nil, meta)
		if txErr != nil {
			return apperr.Internal(txErr)
		}
		if s.hasher.NeedsRehash(user.passwordHash) {
			newHash, hashErr := s.hasher.Hash(password)
			if hashErr == nil {
				_, _ = tx.Exec(ctx, `UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1`, user.ID, newHash)
			}
		}
		return nil
	})
	if err != nil {
		return AuthResult{}, err
	}
	access, err := s.tokens.Issue(user.ID)
	if err != nil {
		return AuthResult{}, apperr.Internal(err)
	}
	return AuthResult{User: user, AccessToken: access.Token, TokenType: "Bearer", ExpiresIn: int(time.Until(access.ExpiresAt).Seconds()), RefreshToken: raw, RefreshExpiresAt: expires}, nil
}

func invalidCredentials() error {
	return &apperr.Error{Kind: apperr.KindUnauthorized, Code: "INVALID_CREDENTIALS", Message: "invalid email or password"}
}

func invalidRefresh() error {
	return &apperr.Error{Kind: apperr.KindUnauthorized, Code: "INVALID_REFRESH_TOKEN", Message: "refresh token is invalid or expired; please sign in again"}
}

func (s *Service) insertSession(ctx context.Context, tx pgx.Tx, userID, familyID uuid.UUID, parentID *uuid.UUID, meta SessionMeta) (string, time.Time, error) {
	token, err := security.NewOpaqueToken()
	if err != nil {
		return "", time.Time{}, err
	}
	ua := meta.UserAgent
	if len(ua) > 256 {
		ua = ua[:256]
	}
	device, _ := json.Marshal(map[string]string{"user_agent": ua, "ip": meta.IP})
	expires := s.now().UTC().Add(s.refreshTTL)
	if _, err := tx.Exec(ctx, `INSERT INTO refresh_sessions (user_id, family_id, parent_id, token_hash, device_metadata, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, userID, familyID, parentID, token.Hash, device, expires); err != nil {
		return "", time.Time{}, err
	}
	return token.Raw, expires, nil
}

// Refresh rotates a refresh token. Presenting an already-rotated or revoked
// token is treated as theft: the entire session family is revoked, committed,
// and the request fails.
func (s *Service) Refresh(ctx context.Context, raw string, meta SessionMeta) (AuthResult, error) {
	if raw == "" {
		return AuthResult{}, invalidRefresh()
	}
	hash := security.HashToken(raw)
	var (
		res     AuthResult
		outcome string
	)
	err := database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		var id, userID, familyID uuid.UUID
		var expiresAt time.Time
		var revokedAt, rotatedAt *time.Time
		err := tx.QueryRow(ctx, `SELECT id, user_id, family_id, expires_at, revoked_at, rotated_at
			FROM refresh_sessions WHERE token_hash = $1 FOR UPDATE`, hash).
			Scan(&id, &userID, &familyID, &expiresAt, &revokedAt, &rotatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			outcome = "invalid"
			return nil
		}
		if err != nil {
			return apperr.Internal(err)
		}
		now := s.now().UTC()
		if revokedAt != nil || rotatedAt != nil {
			if _, err := tx.Exec(ctx, `UPDATE refresh_sessions SET revoked_at = now(), revoked_reason = 'reuse_detected'
				WHERE family_id = $1 AND revoked_at IS NULL`, familyID); err != nil {
				return apperr.Internal(err)
			}
			outcome = "reused"
			return nil
		}
		if !expiresAt.After(now) {
			if _, err := tx.Exec(ctx, `UPDATE refresh_sessions SET revoked_at = now(), revoked_reason = 'expired'
				WHERE family_id = $1 AND revoked_at IS NULL`, familyID); err != nil {
				return apperr.Internal(err)
			}
			outcome = "expired"
			return nil
		}
		var user User
		err = tx.QueryRow(ctx, `SELECT id, email, display_name, password_hash, email_verified_at, created_at, updated_at
			FROM users WHERE id = $1 AND deleted_at IS NULL`, userID).
			Scan(&user.ID, &user.Email, &user.DisplayName, &user.passwordHash, &user.EmailVerifiedAt, &user.CreatedAt, &user.UpdatedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			_, _ = tx.Exec(ctx, `UPDATE refresh_sessions SET revoked_at = now(), revoked_reason = 'user_inactive'
				WHERE family_id = $1 AND revoked_at IS NULL`, familyID)
			outcome = "invalid"
			return nil
		}
		if err != nil {
			return apperr.Internal(err)
		}
		newRaw, newExpires, err := s.insertSession(ctx, tx, userID, familyID, &id, meta)
		if err != nil {
			return apperr.Internal(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE refresh_sessions SET rotated_at = now(), replaced_by = (
			SELECT id FROM refresh_sessions WHERE token_hash = $1) WHERE id = $2`, security.HashToken(newRaw), id); err != nil {
			return apperr.Internal(err)
		}
		access, err := s.tokens.Issue(userID)
		if err != nil {
			return apperr.Internal(err)
		}
		res = AuthResult{User: user, AccessToken: access.Token, TokenType: "Bearer",
			ExpiresIn: int(access.ExpiresAt.Sub(now).Seconds()), RefreshToken: newRaw, RefreshExpiresAt: newExpires}
		outcome = "ok"
		return nil
	})
	if err != nil {
		return AuthResult{}, err
	}
	if outcome != "ok" {
		return AuthResult{}, invalidRefresh()
	}
	return res, nil
}

// Logout revokes the session family owning raw, if it exists. It is idempotent
// and never reveals whether the token existed.
func (s *Service) Logout(ctx context.Context, raw string) error {
	if raw == "" {
		return nil
	}
	_, err := s.pool.Exec(ctx, `UPDATE refresh_sessions SET revoked_at = now(), revoked_reason = 'logout'
		WHERE revoked_at IS NULL AND family_id = (SELECT family_id FROM refresh_sessions WHERE token_hash = $1)`, security.HashToken(raw))
	if err != nil {
		return apperr.Internal(err)
	}
	return nil
}

// ChangePassword verifies the current password, stores a new Argon2id hash and
// revokes every refresh session for the user.
func (s *Service) ChangePassword(ctx context.Context, userID uuid.UUID, current, next string) error {
	if err := validatePassword(next); err != nil {
		return err
	}
	var hash string
	err := s.pool.QueryRow(ctx, `SELECT password_hash FROM users WHERE id = $1 AND deleted_at IS NULL`, userID).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return apperr.NotFound("user")
	}
	if err != nil {
		return apperr.Internal(err)
	}
	if err := s.hasher.Verify(current, hash); err != nil {
		return &apperr.Error{Kind: apperr.KindForbidden, Code: "INVALID_CURRENT_PASSWORD", Message: "current password is incorrect"}
	}
	newHash, err := s.hasher.Hash(next)
	if err != nil {
		return apperr.Internal(err)
	}
	err = database.InTx(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE users SET password_hash = $2, updated_at = now() WHERE id = $1`, userID, newHash); err != nil {
			return apperr.Internal(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE refresh_sessions SET revoked_at = now(), revoked_reason = 'password_changed'
			WHERE user_id = $1 AND revoked_at IS NULL`, userID); err != nil {
			return apperr.Internal(err)
		}
		return nil
	})
	return err
}

// Authenticate verifies a JWT access token and loads the active user.
func (s *Service) Authenticate(ctx context.Context, rawToken string) (User, error) {
	uid, err := s.tokens.Verify(rawToken)
	if err != nil {
		return User{}, apperr.Unauthorized("access token is invalid or expired")
	}
	u, err := s.userByID(ctx, uid)
	if err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *Service) userByID(ctx context.Context, uid uuid.UUID) (User, error) {
	var u User
	err := s.pool.QueryRow(ctx, `SELECT id, email, display_name, password_hash, email_verified_at, created_at, updated_at
		FROM users WHERE id = $1 AND deleted_at IS NULL`, uid).
		Scan(&u.ID, &u.Email, &u.DisplayName, &u.passwordHash, &u.EmailVerifiedAt, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return User{}, apperr.Unauthorized("account is not active")
	}
	if err != nil {
		return User{}, apperr.Internal(err)
	}
	return u, nil
}

// Profile returns the current user and their organization memberships.
func (s *Service) Profile(ctx context.Context, userID uuid.UUID) (Profile, error) {
	u, err := s.userByID(ctx, userID)
	if err != nil {
		return Profile{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT o.id, o.name, o.slug, m.role
		FROM organization_members m JOIN organizations o ON o.id = m.organization_id
		WHERE m.user_id = $1 ORDER BY o.created_at ASC, o.id ASC`, userID)
	if err != nil {
		return Profile{}, apperr.Internal(err)
	}
	defer rows.Close()
	orgs := []OrganizationRef{}
	for rows.Next() {
		var o OrganizationRef
		if err := rows.Scan(&o.ID, &o.Name, &o.Slug, &o.Role); err != nil {
			return Profile{}, apperr.Internal(err)
		}
		orgs = append(orgs, o)
	}
	if err := rows.Err(); err != nil {
		return Profile{}, apperr.Internal(err)
	}
	return Profile{User: u, Organizations: orgs}, nil
}
