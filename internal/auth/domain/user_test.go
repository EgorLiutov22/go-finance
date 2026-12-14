package domain

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateCredentials(t *testing.T) {
	tests := []struct {
		name, email, password string
		ok                    bool
	}{
		{"valid", "user@example.com", "supersecret", true},
		{"no at", "userexample.com", "supersecret", false},
		{"display name form", "User <user@example.com>", "supersecret", false},
		{"short password", "user@example.com", "short", false},
		{"long password", "user@example.com", strings.Repeat("x", 129), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateCredentials(tt.email, tt.password)
			if tt.ok != (err == nil) {
				t.Fatalf("err = %v", err)
			}
			if err != nil && !errors.Is(err, ErrValidation) {
				t.Fatalf("expected ErrValidation, got %v", err)
			}
		})
	}
}

func TestPasswordHasherRoundTrip(t *testing.T) {
	h := PasswordHasher{Iterations: 1000}
	enc, err := h.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, password, encoded string
		want                    bool
	}{
		{"correct", "correct horse", enc, true},
		{"wrong", "correct horsE", enc, false},
		{"malformed hash", "correct horse", "pbkdf2_sha256$x$y", false},
		{"other scheme", "correct horse", strings.Replace(enc, "pbkdf2_sha256", "md5", 1), false},
	}
	for _, tt := range tests {
		if got := h.Verify(tt.password, tt.encoded); got != tt.want {
			t.Fatalf("%s: got %v", tt.name, got)
		}
	}
	if enc2, _ := h.Hash("correct horse"); enc2 == enc {
		t.Fatal("salt must make hashes unique")
	}
}
