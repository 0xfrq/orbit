package security

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
)

// OpaqueToken is a random bearer credential (refresh token, CLI token, agent
// token). Only its SHA-256 hash is persisted; the raw value is shown once.
type OpaqueToken struct {
	Raw  string
	Hash []byte
}

// NewOpaqueToken returns a token with 256 bits of entropy, URL-safe encoded.
func NewOpaqueToken() (OpaqueToken, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return OpaqueToken{}, fmt.Errorf("generate opaque token: %w", err)
	}
	raw := base64.RawURLEncoding.EncodeToString(buf)
	return OpaqueToken{Raw: raw, Hash: HashToken(raw)}, nil
}

// HashToken returns the SHA-256 digest used for at-rest token storage. Because
// tokens carry 256 bits of entropy, a fast hash is appropriate (unlike passwords).
func HashToken(raw string) []byte {
	sum := sha256.Sum256([]byte(raw))
	return sum[:]
}

// RandomID returns a random URL-safe identifier with n bytes of entropy.
func RandomID(n int) (string, error) {
	if n < 8 {
		return "", errors.New("random id requires at least 8 bytes")
	}
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random id: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}
