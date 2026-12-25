package security

import (
	"bytes"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func testKey(t *testing.T, seed byte) []byte {
	t.Helper()
	k := make([]byte, 32)
	for i := range k {
		k[i] = seed + byte(i)
	}
	return k
}

func TestCipherRoundTripAndAADBinding(t *testing.T) {
	key := testKey(t, 1)
	c, err := NewCipher(1, map[int][]byte{1: key})
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	plain := []byte("postgres://user:secret@db:5432/app")
	aad := []byte("orbit:env:env-1:DATABASE_URL")
	ct, ver, err := c.Encrypt(plain, aad)
	if err != nil || ver != 1 {
		t.Fatalf("Encrypt: ver=%d err=%v", ver, err)
	}
	if bytes.Contains(ct, []byte("secret")) {
		t.Fatal("ciphertext leaks plaintext")
	}
	got, err := c.Decrypt(ct, ver, aad)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("Decrypt: got=%q err=%v", got, err)
	}
	if _, err := c.Decrypt(ct, ver, []byte("orbit:env:other:DATABASE_URL")); err == nil {
		t.Fatal("decrypt with different AAD must fail")
	}
	tampered := append([]byte(nil), ct...)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := c.Decrypt(tampered, ver, aad); err == nil {
		t.Fatal("decrypt of tampered ciphertext must fail")
	}
	if _, err := c.Decrypt(ct, 9, aad); err == nil {
		t.Fatal("unknown key version must fail")
	}
	ct2, _, err := c.Encrypt(plain, aad)
	if err != nil {
		t.Fatalf("Encrypt second: %v", err)
	}
	if bytes.Equal(ct, ct2) {
		t.Fatal("encryptions must use fresh nonces")
	}
}

func TestCipherKeyRotation(t *testing.T) {
	k1, k2 := testKey(t, 1), testKey(t, 2)
	c1, err := NewCipher(1, map[int][]byte{1: k1})
	if err != nil {
		t.Fatal(err)
	}
	old, v1, err := c1.Encrypt([]byte("legacy"), nil)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := NewCipher(2, map[int][]byte{1: k1, 2: k2})
	if err != nil {
		t.Fatal(err)
	}
	if c2.ActiveVersion() != 2 {
		t.Fatalf("active version = %d", c2.ActiveVersion())
	}
	fresh, v2, err := c2.Encrypt([]byte("fresh"), nil)
	if err != nil || v2 != 2 {
		t.Fatalf("fresh encrypt: v=%d err=%v", v2, err)
	}
	if p, err := c2.Decrypt(old, v1, nil); err != nil || string(p) != "legacy" {
		t.Fatalf("old ciphertext must decrypt after rotation: %q %v", p, err)
	}
	if p, err := c2.Decrypt(fresh, v2, nil); err != nil || string(p) != "fresh" {
		t.Fatalf("fresh ciphertext: %q %v", p, err)
	}
}

func TestNewCipherValidation(t *testing.T) {
	if _, err := NewCipher(1, nil); err == nil {
		t.Fatal("empty key ring must fail")
	}
	if _, err := NewCipher(2, map[int][]byte{1: testKey(t, 1)}); err == nil {
		t.Fatal("active version missing from ring must fail")
	}
	if _, err := NewCipher(1, map[int][]byte{1: make([]byte, 16)}); err == nil {
		t.Fatal("16-byte key must fail")
	}
}

func TestParseKeyRing(t *testing.T) {
	k1, k2 := testKey(t, 1), testKey(t, 2)
	spec := "1:" + base64.StdEncoding.EncodeToString(k1) + ", 2:" + base64.StdEncoding.EncodeToString(k2)
	keys, err := ParseKeyRing(spec)
	if err != nil {
		t.Fatalf("ParseKeyRing: %v", err)
	}
	if !bytes.Equal(keys[1], k1) || !bytes.Equal(keys[2], k2) {
		t.Fatal("parsed keys differ")
	}
	bad := []string{"", "abc", "1:not-base64", "0:" + base64.StdEncoding.EncodeToString(k1), "1:" + base64.StdEncoding.EncodeToString(k1) + ",1:" + base64.StdEncoding.EncodeToString(k2), "1:" + base64.StdEncoding.EncodeToString(make([]byte, 8))}
	for _, s := range bad {
		if _, err := ParseKeyRing(s); err == nil {
			t.Fatalf("ParseKeyRing(%q) should fail", s)
		}
	}
}

func TestPasswordHashAndVerify(t *testing.T) {
	h := TestHasher()
	hash, err := h.Hash("correct horse battery staple")
	if err != nil {
		t.Fatalf("Hash: %v", err)
	}
	if bytes.Contains([]byte(hash), []byte("battery")) {
		t.Fatal("hash leaks password")
	}
	if err := h.Verify("correct horse battery staple", hash); err != nil {
		t.Fatalf("Verify correct: %v", err)
	}
	if err := h.Verify("wrong password", hash); !errors.Is(err, ErrMismatchedPassword) {
		t.Fatalf("Verify wrong: %v", err)
	}
	if h.NeedsRehash(hash) {
		t.Fatal("fresh hash must not need rehash")
	}
	if _, err := h.Hash(""); err == nil {
		t.Fatal("empty password must fail")
	}
	if _, err := h.Hash(""); err == nil {
		t.Fatal("empty password must fail")
	}
	if err := h.Verify("x", "garbage"); !errors.Is(err, ErrInvalidHash) {
		t.Fatalf("malformed hash should return ErrInvalidHash, got %v", err)
	}
	weak := &PasswordHasher{Memory: 1024, Iterations: 1, Parallelism: 1, SaltLength: 16, KeyLength: 32}
	weakHash, err := weak.Hash("another password value")
	if err != nil {
		t.Fatal(err)
	}
	if !DefaultHasher().NeedsRehash(weakHash) {
		t.Fatal("hash created with lower parameters should need rehash under DefaultHasher")
	}
}

func TestOpaqueTokens(t *testing.T) {
	a, err := NewOpaqueToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewOpaqueToken()
	if err != nil {
		t.Fatal(err)
	}
	if a.Raw == "" || a.Raw == b.Raw {
		t.Fatal("tokens must be non-empty and unique")
	}
	if !bytes.Equal(a.Hash, HashToken(a.Raw)) || len(a.Hash) != 32 {
		t.Fatal("token hash mismatch")
	}
	if bytes.Equal([]byte(a.Raw), a.Hash) {
		t.Fatal("stored hash must not equal raw token")
	}
	if _, err := RandomID(4); err == nil {
		t.Fatal("RandomID with too little entropy must fail")
	}
	if id, err := RandomID(16); err != nil || id == "" {
		t.Fatalf("RandomID: %q %v", id, err)
	}
}

func TestJWTIssueVerifyAndExpiry(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	keys := map[string][]byte{"k1": testKey(t, 1), "k2": testKey(t, 2)}
	iss, err := NewTokenIssuer(JWTIssuer, JWTAudience, "k1", keys, 15*time.Minute)
	if err != nil {
		t.Fatalf("NewTokenIssuer: %v", err)
	}
	iss.now = func() time.Time { return now }
	uid := uuid.New()
	tok, err := iss.Issue(uid)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if tok.Token == "" || !tok.ExpiresAt.Equal(now.Add(15*time.Minute)) {
		t.Fatalf("unexpected token metadata: %+v", tok)
	}
	got, err := iss.Verify(tok.Token)
	if err != nil || got != uid {
		t.Fatalf("Verify: got=%v err=%v", got, err)
	}
	// Tampered signature must be rejected.
	tampered := tok.Token[:len(tok.Token)-2] + "xx"
	if _, err := iss.Verify(tampered); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("tampered token: %v", err)
	}
	// Expired token must be rejected.
	iss.now = func() time.Time { return now.Add(time.Hour) }
	if _, err := iss.Verify(tok.Token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("expired token: %v", err)
	}
	// Foreign audience must be rejected.
	other, err := NewTokenIssuer(JWTIssuer, "other-audience", "k1", keys, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	other.now = func() time.Time { return now }
	if _, err := other.Verify(tok.Token); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("wrong audience: %v", err)
	}
	// Rotation accepts tokens signed with the old key while verifying with the new ring.
	rot, err := NewTokenIssuer(JWTIssuer, JWTAudience, "k2", keys, 15*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	rot.now = func() time.Time { return now }
	if got, err := rot.Verify(tok.Token); err != nil || got != uid {
		t.Fatalf("verify after rotation: got=%v err=%v", got, err)
	}
}

func TestTokenIssuerValidation(t *testing.T) {
	keys := map[string][]byte{"k1": testKey(t, 1)}
	if _, err := NewTokenIssuer("", "aud", "k1", keys, time.Minute); err == nil {
		t.Fatal("empty issuer must fail")
	}
	if _, err := NewTokenIssuer("iss", "aud", "k1", keys, 10*time.Second); err == nil {
		t.Fatal("too-short ttl must fail")
	}
	if _, err := NewTokenIssuer("iss", "aud", "missing", keys, time.Minute); err == nil {
		t.Fatal("missing active kid must fail")
	}
	if _, err := NewTokenIssuer("iss", "aud", "k1", map[string][]byte{"k1": make([]byte, 8)}, time.Minute); err == nil {
		t.Fatal("short key must fail")
	}
}
