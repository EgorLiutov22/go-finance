package jwt

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

const secret = "test-secret-test-secret-test-secret-123"

func TestIssueAndParse(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	m, err := New(secret, time.Hour, "expense-tracker")
	if err != nil {
		t.Fatal(err)
	}
	m = m.WithClock(func() time.Time { return now })

	token, exp, err := m.Issue(42, "a@b.c")
	if err != nil {
		t.Fatal(err)
	}
	if !exp.Equal(now.Add(time.Hour)) {
		t.Fatalf("exp = %v", exp)
	}
	other, _ := New(strings.Repeat("x", 40), time.Hour, "expense-tracker")
	otherIssuer, _ := New(secret, time.Hour, "someone-else")
	later := m.WithClock(func() time.Time { return now.Add(2 * time.Hour) })

	parts := strings.Split(token, ".")
	noneHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))

	tests := []struct {
		name    string
		mgr     *Manager
		token   string
		wantErr error
	}{
		{"valid", m, token, nil},
		{"garbage", m, "abc", ErrMalformed},
		{"wrong secret", other.WithClock(func() time.Time { return now }), token, ErrSignature},
		{"tampered payload", m, parts[0] + "." + parts[1] + "x." + parts[2], ErrSignature},
		{"alg none", m, noneHeader + "." + parts[1] + ".", ErrSignature},
		{"expired", later, token, ErrExpired},
		{"wrong issuer", otherIssuer.WithClock(func() time.Time { return now }), token, ErrInvalidClaim},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := tt.mgr.Parse(tt.token)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil {
				id, _ := c.UserID()
				if id != 42 || c.Email != "a@b.c" {
					t.Fatalf("claims = %+v", c)
				}
			}
		})
	}
}

func TestNewRejectsShortSecret(t *testing.T) {
	if _, err := New("short", time.Hour, ""); err == nil {
		t.Fatal("expected error for short secret")
	}
}
