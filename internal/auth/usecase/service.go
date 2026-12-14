// Package usecase implements registration and login.
package usecase

import (
	"context"
	"errors"
	"time"

	"expense-tracker/internal/auth/domain"
)

// UserRepository is the storage port.
type UserRepository interface {
	// Create returns domain.ErrEmailTaken when the email exists.
	Create(ctx context.Context, email, passwordHash string) (domain.User, error)
	// GetByEmail returns domain.ErrNotFound when there is no such user.
	GetByEmail(ctx context.Context, email string) (domain.User, error)
}

// TokenIssuer creates access tokens (implemented by pkg/jwt.Manager).
type TokenIssuer interface {
	Issue(userID int64, email string) (string, time.Time, error)
}

type Service struct {
	users  UserRepository
	hasher domain.PasswordHasher
	tokens TokenIssuer
}

func NewService(users UserRepository, hasher domain.PasswordHasher, tokens TokenIssuer) *Service {
	return &Service{users: users, hasher: hasher, tokens: tokens}
}

func (s *Service) Register(ctx context.Context, email, password string) (domain.User, error) {
	email = domain.NormalizeEmail(email)
	if err := domain.ValidateCredentials(email, password); err != nil {
		return domain.User{}, err
	}
	hash, err := s.hasher.Hash(password)
	if err != nil {
		return domain.User{}, err
	}
	return s.users.Create(ctx, email, hash)
}

// LoginResult is returned on successful login.
type LoginResult struct {
	Token     string
	ExpiresAt time.Time
	UserID    int64
}

func (s *Service) Login(ctx context.Context, email, password string) (LoginResult, error) {
	email = domain.NormalizeEmail(email)
	u, err := s.users.GetByEmail(ctx, email)
	if errors.Is(err, domain.ErrNotFound) {
		// Same error as a wrong password, so emails cannot be enumerated.
		return LoginResult{}, domain.ErrInvalidCredentials
	}
	if err != nil {
		return LoginResult{}, err
	}
	if !s.hasher.Verify(password, u.PasswordHash) {
		return LoginResult{}, domain.ErrInvalidCredentials
	}
	token, exp, err := s.tokens.Issue(u.ID, u.Email)
	if err != nil {
		return LoginResult{}, err
	}
	return LoginResult{Token: token, ExpiresAt: exp, UserID: u.ID}, nil
}
