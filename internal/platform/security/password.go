package security

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"strings"

	"golang.org/x/crypto/argon2"
)

// PasswordHasher hashes passwords with Argon2id (RFC 9106). Parameters are
// stored in each encoded hash so they can be raised later without breaking
// existing credentials; NeedsRehash reports when an old hash should be upgraded.
type PasswordHasher struct {
	Memory      uint32 // KiB
	Iterations  uint32
	Parallelism uint8
	SaltLength  uint32
	KeyLength   uint32
}

var (
	ErrInvalidHash         = errors.New("password hash is malformed")
	ErrIncompatibleVersion = errors.New("password hash uses an incompatible argon2 version")
	ErrMismatchedPassword  = errors.New("password does not match")
)

// DefaultHasher returns OWASP-aligned parameters (64 MiB, 3 passes, 2 lanes).
func DefaultHasher() *PasswordHasher {
	return &PasswordHasher{
		Memory:      64 * 1024,
		Iterations:  3,
		Parallelism: 2,
		SaltLength:  16,
		KeyLength:   32,
	}
}

// TestHasher is a deliberately cheap configuration for unit tests only.
func TestHasher() *PasswordHasher {
	return &PasswordHasher{Memory: 8 * 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
}

func (h *PasswordHasher) scaled() *PasswordHasher {
	c := *h
	if runtime.NumCPU() < int(c.Parallelism) {
		c.Parallelism = uint8(max(runtime.NumCPU(), 1))
	}
	return &c
}

// Hash encodes a password in the PHC string format:
// $argon2id$v=19$m=65536,t=3,p=2$<salt>$<hash>
func (h *PasswordHasher) Hash(password string) (string, error) {
	if password == "" {
		return "", errors.New("password must not be empty")
	}
	salt := make([]byte, h.SaltLength)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate password salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, h.Iterations, h.Memory, h.Parallelism, h.KeyLength)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, h.Memory, h.Iterations, h.Parallelism,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

type argon2Params struct {
	memory      uint32
	iterations  uint32
	parallelism uint8
	salt        []byte
	key         []byte
}

func decodeHash(encoded string) (*argon2Params, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return nil, ErrInvalidHash
	}
	var version int
	if _, err := fmt.Sscanf(parts[2], "v=%d", &version); err != nil {
		return nil, ErrInvalidHash
	}
	if version != argon2.Version {
		return nil, ErrIncompatibleVersion
	}
	p := &argon2Params{}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &p.memory, &p.iterations, &p.parallelism); err != nil {
		return nil, ErrInvalidHash
	}
	// Bound attacker-controlled parameters to prevent DoS if a hash is ever
	// corrupted or comes from an untrusted import.
	if p.memory < 8 || p.memory > 1024*1024 || p.iterations < 1 || p.iterations > 10 || p.parallelism < 1 || p.parallelism > 16 {
		return nil, ErrInvalidHash
	}
	var err error
	if p.salt, err = base64.RawStdEncoding.DecodeString(parts[4]); err != nil || len(p.salt) < 8 {
		return nil, ErrInvalidHash
	}
	if p.key, err = base64.RawStdEncoding.DecodeString(parts[5]); err != nil || len(p.key) < 16 {
		return nil, ErrInvalidHash
	}
	return p, nil
}

// Verify derives the key with the stored parameters and compares in constant time.
func (h *PasswordHasher) Verify(password, encoded string) error {
	p, err := decodeHash(encoded)
	if err != nil {
		return err
	}
	key := argon2.IDKey([]byte(password), p.salt, p.iterations, p.memory, p.parallelism, uint32(len(p.key)))
	if subtle.ConstantTimeCompare(key, p.key) != 1 {
		return ErrMismatchedPassword
	}
	return nil
}

// NeedsRehash reports whether encoded was produced with weaker parameters than
// the hasher is currently configured for.
func (h *PasswordHasher) NeedsRehash(encoded string) bool {
	p, err := decodeHash(encoded)
	if err != nil {
		return true
	}
	return p.memory < h.Memory || p.iterations < h.Iterations || p.parallelism < h.Parallelism || uint32(len(p.key)) < h.KeyLength
}
