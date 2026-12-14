// Package httpapi is the Gateway's HTTP layer: routing, JSON validation, JWT
// middleware and the unified error format. It talks to backends only through
// the LedgerClient/AuthClient interfaces, so it is tested without gRPC.
package httpapi

import (
	"context"

	"expense-tracker/pkg/jwt"
)

type TransactionInput struct {
	AmountCents int64
	Category    string
	Description string
	Date        string // YYYY-MM-DD
}

type Transaction struct {
	ID          int64
	AmountCents int64
	Category    string
	Description string
	Date        string
	CreatedAt   string
}

type TransactionFilter struct {
	From, To, Category string
	Limit, Offset      int
}

type Budget struct {
	Category   string
	LimitCents int64
	UpdatedAt  string
}

type CategorySummary struct {
	Category          string
	SpentCents        int64
	TransactionsCount int
	BudgetCents       int64
	HasBudget         bool
	BudgetUsedPercent float64
	Exceeded          bool
}

type Summary struct {
	From, To          string
	TotalCents        int64
	TransactionsCount int
	TotalBudgetCents  int64
	BudgetUsedPercent float64
	Categories        []CategorySummary
	Cached            bool
}

type RowError struct {
	Row     int
	Message string
}

type ImportResult struct {
	Total, Created, Failed int
	Errors                 []RowError
}

type LoginResult struct {
	AccessToken string
	TokenType   string
	ExpiresAt   int64
	UserID      int64
}

// LedgerClient is implemented by the gRPC client of the Ledger service.
// Implementations return *APIError for errors that must reach the client.
type LedgerClient interface {
	CreateTransaction(ctx context.Context, userID int64, in TransactionInput) (Transaction, error)
	ListTransactions(ctx context.Context, userID int64, f TransactionFilter) ([]Transaction, error)
	UpsertBudget(ctx context.Context, userID int64, category string, limitCents int64) (Budget, error)
	ListBudgets(ctx context.Context, userID int64) ([]Budget, error)
	Summary(ctx context.Context, userID int64, from, to string) (Summary, error)
	ExportCSV(ctx context.Context, userID int64, f TransactionFilter) ([]byte, error)
	ImportCSV(ctx context.Context, userID int64, content []byte) (ImportResult, error)
	BulkCreate(ctx context.Context, userID int64, items []TransactionInput) (ImportResult, error)
}

// AuthClient is implemented by the gRPC client of the Auth service.
type AuthClient interface {
	Register(ctx context.Context, email, password string) (int64, error)
	Login(ctx context.Context, email, password string) (LoginResult, error)
}

// TokenVerifier validates access tokens (pkg/jwt.Manager).
type TokenVerifier interface {
	Parse(token string) (jwt.Claims, error)
}
