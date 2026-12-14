package usecase

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"expense-tracker/internal/auth/domain"
	"expense-tracker/pkg/jwt"
)

type memUsers struct {
	mu    sync.Mutex
	byKey map[string]domain.User
}

func (m *memUsers) Create(_ context.Context, email, hash string) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.byKey[email]; ok {
		return domain.User{}, domain.ErrEmailTaken
	}
	u := domain.User{ID: int64(len(m.byKey) + 1), Email: email, PasswordHash: hash}
	m.byKey[email] = u
	return u, nil
}

func (m *memUsers) GetByEmail(_ context.Context, email string) (domain.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.byKey[email]
	if !ok {
		return domain.User{}, domain.ErrNotFound
	}
	return u, nil
}

func newService(t *testing.T) (*Service, *jwt.Manager) {
	t.Helper()
	mgr, err := jwt.New("0123456789abcdef0123456789abcdef", time.Hour, "test")
	if err != nil {
		t.Fatal(err)
	}
	return NewService(&memUsers{byKey: map[string]domain.User{}}, domain.PasswordHasher{Iterations: 1000}, mgr), mgr
}

func TestRegisterAndLogin(t *testing.T) {
	ctx := context.Background()
	svc, mgr := newService(t)

	if _, err := svc.Register(ctx, " User@Example.com ", "supersecret"); err != nil {
		t.Fatalf("register: %v", err)
	}

	tests := []struct {
		name     string
		email    string
		password string
		wantErr  error
	}{
		{"ok, email is case-insensitive", "user@example.COM", "supersecret", nil},
		{"wrong password", "user@example.com", "wrong-password", domain.ErrInvalidCredentials},
		{"unknown user", "nobody@example.com", "supersecret", domain.ErrInvalidCredentials},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := svc.Login(ctx, tt.email, tt.password)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil {
				c, err := mgr.Parse(res.Token)
				if err != nil {
					t.Fatalf("token invalid: %v", err)
				}
				if c.Email != "user@example.com" {
					t.Fatalf("email claim = %q", c.Email)
				}
			}
		})
	}
}

func TestRegisterValidation(t *testing.T) {
	ctx := context.Background()
	svc, _ := newService(t)
	_, _ = svc.Register(ctx, "taken@example.com", "supersecret")

	tests := []struct {
		name, email, password string
		wantErr               error
	}{
		{"bad email", "not-an-email", "supersecret", domain.ErrValidation},
		{"short password", "a@example.com", "123", domain.ErrValidation},
		{"duplicate", "TAKEN@example.com", "supersecret", domain.ErrEmailTaken},
		{"ok", "new@example.com", "supersecret", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := svc.Register(ctx, tt.email, tt.password)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestPasswordHasher(t *testing.T) {
	h := domain.PasswordHasher{Iterations: 1000}
	enc, err := h.Hash("p@ssw0rd!")
	if err != nil {
		t.Fatal(err)
	}
	if !h.Verify("p@ssw0rd!", enc) {
		t.Fatal("correct password rejected")
	}
	for _, bad := range []string{"", "p@ssw0rd", "garbage$hash"} {
		if h.Verify(bad, enc) {
			t.Fatalf("wrong password %q accepted", bad)
		}
	}
	if h.Verify("p@ssw0rd!", "not-a-hash") {
		t.Fatal("malformed hash accepted")
	}
}
