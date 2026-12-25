// Package slug builds URL-safe DNS label slugs from display names.
package slug

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
)

const maxLen = 32

// From converts a human name into a lowercase slug matching
// ^[a-z0-9]([a-z0-9-]*[a-z0-9])? and at most 32 characters. It returns
// fallback when the input contains no usable ASCII alphanumerics.
func From(name, fallback string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			lastDash = false
		case r == '-' || r == '_' || r == ' ' || r == '.' || r == '/' || r == '\\':
			if b.Len() > 0 && !lastDash {
				b.WriteByte('-')
				lastDash = true
			}
		default:
			// Non-ASCII characters are dropped rather than transliterated to
			// keep behavior deterministic across platforms.
		}
		if b.Len() >= maxLen {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		out = fallback
	}
	if len(out) > maxLen {
		out = strings.TrimRight(out[:maxLen], "-")
	}
	return out
}

// Suffix appends a short random DNS-safe suffix, trimming the base so the
// result never exceeds maxLen.
func Suffix(base string) string {
	var buf [3]byte
	_, _ = rand.Read(buf[:])
	s := hex.EncodeToString(buf[:])
	room := maxLen - 1 - len(s)
	if len(base) > room {
		base = strings.TrimRight(base[:room], "-")
	}
	if base == "" {
		return s
	}
	return base + "-" + s
}
