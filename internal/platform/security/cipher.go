// Package security contains audited primitives for passwords, tokens, JWTs and
// authenticated encryption. Nothing in this package logs secret material.
package security

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Cipher performs AES-256-GCM authenticated encryption with a versioned key
// ring. Ciphertext layout: nonce (12 bytes) || sealed ciphertext+tag.
// The key version is stored alongside the ciphertext, never inside it.
type Cipher struct {
	keys   map[int][]byte
	active int
}

const (
	aesKeySize   = 32
	gcmNonceSize = 12
)

// NewCipher validates the key ring (32-byte keys, active version present).
func NewCipher(active int, keys map[int][]byte) (*Cipher, error) {
	if len(keys) == 0 {
		return nil, errors.New("cipher: at least one key is required")
	}
	if _, ok := keys[active]; !ok {
		return nil, fmt.Errorf("cipher: active key version %d not present in key ring", active)
	}
	copied := make(map[int][]byte, len(keys))
	for v, k := range keys {
		if len(k) != aesKeySize {
			return nil, fmt.Errorf("cipher: key version %d must be %d bytes, got %d", v, aesKeySize, len(k))
		}
		copied[v] = append([]byte(nil), k...)
	}
	return &Cipher{keys: copied, active: active}, nil
}

// ParseKeyRing parses "version:base64key,version:base64key" into a key map.
func ParseKeyRing(spec string) (map[int][]byte, error) {
	keys := map[int][]byte{}
	for _, part := range strings.Split(spec, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		verStr, keyB64, ok := strings.Cut(part, ":")
		if !ok {
			return nil, errors.New("secret key entry must be formatted version:base64")
		}
		ver, err := strconv.Atoi(strings.TrimSpace(verStr))
		if err != nil || ver <= 0 {
			return nil, fmt.Errorf("secret key version %q is invalid", verStr)
		}
		if _, dup := keys[ver]; dup {
			return nil, fmt.Errorf("duplicate secret key version %d", ver)
		}
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(keyB64))
		if err != nil {
			return nil, fmt.Errorf("secret key version %d is not valid base64: %w", ver, err)
		}
		if len(raw) != aesKeySize {
			return nil, fmt.Errorf("secret key version %d must decode to %d bytes", ver, aesKeySize)
		}
		keys[ver] = raw
	}
	if len(keys) == 0 {
		return nil, errors.New("no secret keys configured")
	}
	return keys, nil
}

// ActiveVersion returns the key version used for new encryptions.
func (c *Cipher) ActiveVersion() int { return c.active }

// Encrypt seals plaintext with the active key. aad binds the ciphertext to its
// context (for example environment ID + variable name) so ciphertext cannot be
// transplanted between rows.
func (c *Cipher) Encrypt(plaintext, aad []byte) ([]byte, int, error) {
	key := c.keys[c.active]
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, 0, fmt.Errorf("cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, 0, fmt.Errorf("cipher: %w", err)
	}
	nonce := make([]byte, gcmNonceSize)
	if _, err := rand.Read(nonce); err != nil {
		return nil, 0, fmt.Errorf("cipher: nonce generation failed: %w", err)
	}
	out := make([]byte, 0, gcmNonceSize+len(plaintext)+gcm.Overhead())
	out = append(out, nonce...)
	out = gcm.Seal(out, nonce, plaintext, aad)
	return out, c.active, nil
}

// Decrypt opens ciphertext produced under keyVersion.
func (c *Cipher) Decrypt(ciphertext []byte, keyVersion int, aad []byte) ([]byte, error) {
	key, ok := c.keys[keyVersion]
	if !ok {
		return nil, fmt.Errorf("cipher: unknown key version %d", keyVersion)
	}
	if len(ciphertext) < gcmNonceSize+16 {
		return nil, errors.New("cipher: ciphertext is truncated")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("cipher: %w", err)
	}
	nonce := ciphertext[:gcmNonceSize]
	plain, err := gcm.Open(nil, nonce, ciphertext[gcmNonceSize:], aad)
	if err != nil {
		return nil, errors.New("cipher: authentication failed")
	}
	return plain, nil
}

// GenerateKey returns a fresh random 32-byte key.
func GenerateKey() ([]byte, error) {
	k := make([]byte, aesKeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	return k, nil
}
