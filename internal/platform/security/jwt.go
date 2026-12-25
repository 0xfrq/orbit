package security

import (
	"errors"
	"fmt"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const (
	JWTIssuer   = "orbit"
	JWTAudience = "orbit-api"
)

var ErrInvalidToken = errors.New("invalid or expired access token")

// TokenIssuer signs and verifies short-lived access tokens. Keys are indexed by
// key ID so signing keys can be rotated: keep old keys in the ring while tokens
// signed with them expire, and switch ActiveKID to the new key. Only HS256 is
// accepted, which prevents algorithm-confusion attacks.
type TokenIssuer struct {
	issuer   string
	audience string
	active   string
	keys     map[string][]byte
	ttl      time.Duration
	now      func() time.Time
}

// NewTokenIssuer validates the key ring and returns an issuer.
func NewTokenIssuer(issuer, audience, activeKID string, keys map[string][]byte, ttl time.Duration) (*TokenIssuer, error) {
	if issuer == "" || audience == "" {
		return nil, errors.New("jwt: issuer and audience are required")
	}
	if ttl < time.Minute || ttl > 24*time.Hour {
		return nil, errors.New("jwt: access token ttl must be between 1m and 24h")
	}
	if len(keys) == 0 {
		return nil, errors.New("jwt: at least one signing key is required")
	}
	if _, ok := keys[activeKID]; !ok {
		return nil, fmt.Errorf("jwt: active key id %q not present in key ring", activeKID)
	}
	copied := make(map[string][]byte, len(keys))
	for kid, k := range keys {
		if kid == "" {
			return nil, errors.New("jwt: key id must not be empty")
		}
		if len(k) < 32 {
			return nil, fmt.Errorf("jwt: key %q must be at least 32 bytes", kid)
		}
		copied[kid] = append([]byte(nil), k...)
	}
	return &TokenIssuer{issuer: issuer, audience: audience, active: activeKID, keys: copied, ttl: ttl, now: time.Now}, nil
}

// AccessToken is the signed token and its expiry.
type AccessToken struct {
	Token     string
	ExpiresAt time.Time
}

type accessClaims struct {
	jwt.RegisteredClaims
}

// Issue signs a short-lived access token for the user. Only non-sensitive
// identity (subject user ID) is embedded.
func (t *TokenIssuer) Issue(userID uuid.UUID) (AccessToken, error) {
	now := t.now().UTC()
	exp := now.Add(t.ttl)
	jti, err := RandomID(16)
	if err != nil {
		return AccessToken{}, err
	}
	claims := accessClaims{RegisteredClaims: jwt.RegisteredClaims{
		Issuer:    t.issuer,
		Subject:   userID.String(),
		Audience:  jwt.ClaimStrings{t.audience},
		ExpiresAt: jwt.NewNumericDate(exp),
		NotBefore: jwt.NewNumericDate(now.Add(-5 * time.Second)),
		IssuedAt:  jwt.NewNumericDate(now),
		ID:        jti,
	}}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tok.Header["kid"] = t.active
	signed, err := tok.SignedString(t.keys[t.active])
	if err != nil {
		return AccessToken{}, fmt.Errorf("sign access token: %w", err)
	}
	return AccessToken{Token: signed, ExpiresAt: exp}, nil
}

// Verify checks signature, key id, algorithm, issuer, audience, expiry, nbf and
// iat, and returns the authenticated user ID.
func (t *TokenIssuer) Verify(raw string) (uuid.UUID, error) {
	claims := &accessClaims{}
	_, err := jwt.ParseWithClaims(raw, claims, func(tok *jwt.Token) (any, error) {
		kid, _ := tok.Header["kid"].(string)
		key, ok := t.keys[kid]
		if !ok {
			return nil, fmt.Errorf("unknown key id")
		}
		return key, nil
	},
		jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
		jwt.WithIssuer(t.issuer),
		jwt.WithAudience(t.audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(15*time.Second),
		jwt.WithTimeFunc(t.now),
	)
	if err != nil {
		return uuid.Nil, ErrInvalidToken
	}
	id, err := uuid.Parse(claims.Subject)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, ErrInvalidToken
	}
	return id, nil
}

// TTL returns the configured access-token lifetime.
func (t *TokenIssuer) TTL() time.Duration { return t.ttl }
