// Package domain holds Auth entities, rules and password hashing.
package domain

import (
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/mail"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var (
	ErrValidation         = errors.New("validation failed")
	ErrEmailTaken         = errors.New("email is already registered")
	ErrNotFound           = errors.New("user not found")
	ErrInvalidCredentials = errors.New("invalid email or password")
)

type User struct {
	ID           int64
	Email        string
	PasswordHash string
	CreatedAt    time.Time
}

const (
	MinPasswordLen = 8
	MaxPasswordLen = 128
)

// NormalizeEmail lowercases and trims the address.
func NormalizeEmail(e string) string { return strings.ToLower(strings.TrimSpace(e)) }

// ValidateCredentials checks registration input.
func ValidateCredentials(email, password string) error {
	var msgs []string
	if a, err := mail.ParseAddress(email); err != nil || a.Address != email || len(email) > 254 {
		msgs = append(msgs, "email: must be a valid email address")
	}
	if n := utf8.RuneCountInString(password); n < MinPasswordLen || n > MaxPasswordLen {
		msgs = append(msgs, fmt.Sprintf("password: must be %d-%d characters", MinPasswordLen, MaxPasswordLen))
	}
	if len(msgs) > 0 {
		return fmt.Errorf("%w: %s", ErrValidation, strings.Join(msgs, "; "))
	}
	return nil
}

// PasswordHasher hashes passwords with PBKDF2-HMAC-SHA256 (Go 1.24 stdlib).
// Format: pbkdf2_sha256$<iterations>$<salt b64>$<hash b64>.
type PasswordHasher struct {
	Iterations int
}

const keyLen = 32

func (h PasswordHasher) Hash(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, h.Iterations, keyLen)
	if err != nil {
		return "", err
	}
	enc := base64.RawStdEncoding
	return fmt.Sprintf("pbkdf2_sha256$%d$%s$%s", h.Iterations, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

func (h PasswordHasher) Verify(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2_sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 {
		return false
	}
	enc := base64.RawStdEncoding
	salt, err1 := enc.DecodeString(parts[2])
	want, err2 := enc.DecodeString(parts[3])
	if err1 != nil || err2 != nil {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, iter, len(want))
	if err != nil {
		return false
	}
	return hmac.Equal(got, want)
}
