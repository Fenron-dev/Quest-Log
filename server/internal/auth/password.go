// Package auth signs users in with a password and issues short-lived access
// tokens plus rotating refresh tokens.
package auth

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// DefaultIterations is the PBKDF2-HMAC-SHA256 work factor for new hashes
// (OWASP recommendation). The count is stored with each hash, so it can be
// raised later without breaking existing passwords.
const DefaultIterations = 600_000

const (
	hashScheme    = "pbkdf2-sha256"
	saltLen       = 16
	keyLen        = 32
	minIterations = 1_000
	maxIterations = 10_000_000
)

var b64 = base64.RawStdEncoding

// HashPassword returns an encoded PBKDF2 hash of password.
func HashPassword(password string) (string, error) {
	return HashPasswordWithIterations(password, DefaultIterations)
}

// HashPasswordWithIterations is HashPassword with a chosen work factor; tests
// use a low one to stay fast.
func HashPasswordWithIterations(password string, iterations int) (string, error) {
	if iterations < minIterations || iterations > maxIterations {
		return "", fmt.Errorf("auth: iterations must be between %d and %d", minIterations, maxIterations)
	}
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, keyLen)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s$%d$%s$%s", hashScheme, iterations, b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// CheckPassword reports whether password matches the encoded hash. It takes
// about as long for a malformed hash as for a real one.
func CheckPassword(encoded, password string) bool {
	iterations, salt, want, err := parseHash(encoded)
	if err != nil {
		equalizeTiming(password)
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(want))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, want) == 1
}

func parseHash(encoded string) (int, []byte, []byte, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != hashScheme {
		return 0, nil, nil, errors.New("auth: unknown hash format")
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < minIterations || iterations > maxIterations {
		return 0, nil, nil, errors.New("auth: bad iteration count")
	}
	salt, err := b64.DecodeString(parts[2])
	if err != nil || len(salt) < saltLen {
		return 0, nil, nil, errors.New("auth: bad salt")
	}
	key, err := b64.DecodeString(parts[3])
	if err != nil || len(key) != keyLen {
		return 0, nil, nil, errors.New("auth: bad key")
	}
	return iterations, salt, key, nil
}

var (
	dummyOnce sync.Once
	dummyHash string
)

// equalizeTiming spends as long as a real check, so a missing user or a
// malformed hash can't be told apart from a wrong password by timing.
func equalizeTiming(password string) {
	dummyOnce.Do(func() {
		dummyHash, _ = HashPassword("not a real password")
	})
	if iterations, salt, want, err := parseHash(dummyHash); err == nil {
		_, _ = pbkdf2.Key(sha256.New, password, salt, iterations, len(want))
	}
}

// readableAlphabet leaves out characters that are easy to confuse.
const readableAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// GeneratePassword returns a random password of four groups of five
// characters (about 99 bits).
func GeneratePassword() (string, error) {
	var b strings.Builder
	buf := make([]byte, 1)
	for i := 0; i < 20; {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		// Rejection sampling keeps every character equally likely.
		if int(buf[0]) >= 256-256%len(readableAlphabet) {
			continue
		}
		if i > 0 && i%5 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(readableAlphabet[int(buf[0])%len(readableAlphabet)])
		i++
	}
	return b.String(), nil
}
