package main

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"time"
	"unicode"
)

// sessionIDTimeFormat is the YYYY-MM-DD-HHMMSS prefix of every session ID.
const sessionIDTimeFormat = "2006-01-02-150405"

// slugMaxLen caps the slug portion of a session ID.
const slugMaxLen = 30

// entropyBytes sizes the random suffix of a session ID.
const entropyBytes = 4

// newSessionID returns <YYYY-MM-DD-HHMMSS>-<slug>-<hex> from now, message and random bytes.
func newSessionID(now time.Time, message string) string {
	return now.UTC().Format(sessionIDTimeFormat) + "-" + slugify(message) + "-" + entropy()
}

// entropy hex-encodes [entropyBytes] random bytes, zeros on read error.
func entropy() string {
	var b [entropyBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return strings.Repeat("0", entropyBytes*2)
	}
	return hex.EncodeToString(b[:])
}

// slugify returns a lowercase hyphenated slug capped at [slugMaxLen].
func slugify(s string) string {
	var b strings.Builder
	b.Grow(slugMaxLen)
	lastDash := false
	for _, r := range s {
		if b.Len() >= slugMaxLen {
			break
		}
		switch r = unicode.ToLower(r); {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			lastDash = false
		default:
			if !lastDash && b.Len() > 0 {
				b.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if out == "" {
		return "session"
	}
	return out
}
