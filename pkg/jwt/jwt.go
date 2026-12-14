// Package jwt implements a minimal HS256 JSON Web Token issuer/verifier on the
// standard library. Auth issues tokens, Gateway verifies them with the same secret.
package jwt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	ErrMalformed    = errors.New("token is malformed")
	ErrSignature    = errors.New("token signature is invalid")
	ErrExpired      = errors.New("token is expired")
	ErrInvalidClaim = errors.New("token claims are invalid")
)

const MinSecretLen = 32

// Claims is the token payload.
type Claims struct {
	Subject   string `json:"sub"`
	Email     string `json:"email,omitempty"`
	Issuer    string `json:"iss"`
	IssuedAt  int64  `json:"iat"`
	ExpiresAt int64  `json:"exp"`
}

// UserID parses the subject as a numeric user id.
func (c Claims) UserID() (int64, error) {
	id, err := strconv.ParseInt(c.Subject, 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrInvalidClaim
	}
	return id, nil
}

type header struct {
	Alg string `json:"alg"`
	Typ string `json:"typ"`
}

var b64 = base64.RawURLEncoding

// Manager signs and verifies tokens.
type Manager struct {
	secret []byte
	ttl    time.Duration
	issuer string
	now    func() time.Time
}

// New creates a Manager. The secret must be at least MinSecretLen bytes.
func New(secret string, ttl time.Duration, issuer string) (*Manager, error) {
	if len(secret) < MinSecretLen {
		return nil, fmt.Errorf("jwt secret must be at least %d characters", MinSecretLen)
	}
	if ttl <= 0 {
		return nil, errors.New("jwt ttl must be positive")
	}
	return &Manager{secret: []byte(secret), ttl: ttl, issuer: issuer, now: time.Now}, nil
}

// WithClock replaces the time source (for tests).
func (m *Manager) WithClock(now func() time.Time) *Manager {
	cp := *m
	cp.now = now
	return &cp
}

// Issue creates a signed token for the user.
func (m *Manager) Issue(userID int64, email string) (string, time.Time, error) {
	now := m.now().UTC()
	exp := now.Add(m.ttl)
	claims := Claims{
		Subject:   strconv.FormatInt(userID, 10),
		Email:     email,
		Issuer:    m.issuer,
		IssuedAt:  now.Unix(),
		ExpiresAt: exp.Unix(),
	}
	h, _ := json.Marshal(header{Alg: "HS256", Typ: "JWT"})
	p, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, err
	}
	signingInput := b64.EncodeToString(h) + "." + b64.EncodeToString(p)
	return signingInput + "." + b64.EncodeToString(m.sign(signingInput)), exp, nil
}

// Parse verifies the signature, algorithm, issuer and expiry and returns claims.
func (m *Manager) Parse(token string) (Claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return Claims{}, ErrMalformed
	}
	hb, err := b64.DecodeString(parts[0])
	if err != nil {
		return Claims{}, ErrMalformed
	}
	var h header
	if err := json.Unmarshal(hb, &h); err != nil {
		return Claims{}, ErrMalformed
	}
	// Only HS256 is accepted: protects from "alg":"none" and algorithm confusion.
	if h.Alg != "HS256" {
		return Claims{}, ErrSignature
	}
	sig, err := b64.DecodeString(parts[2])
	if err != nil {
		return Claims{}, ErrMalformed
	}
	if !hmac.Equal(sig, m.sign(parts[0]+"."+parts[1])) {
		return Claims{}, ErrSignature
	}
	pb, err := b64.DecodeString(parts[1])
	if err != nil {
		return Claims{}, ErrMalformed
	}
	var c Claims
	if err := json.Unmarshal(pb, &c); err != nil {
		return Claims{}, ErrMalformed
	}
	if m.issuer != "" && c.Issuer != m.issuer {
		return Claims{}, ErrInvalidClaim
	}
	if c.ExpiresAt == 0 || m.now().Unix() >= c.ExpiresAt {
		return Claims{}, ErrExpired
	}
	if _, err := c.UserID(); err != nil {
		return Claims{}, err
	}
	return c, nil
}

func (m *Manager) sign(input string) []byte {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(input))
	return mac.Sum(nil)
}
