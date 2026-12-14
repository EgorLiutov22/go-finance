// Package usecase implements Ledger application logic on top of ports
// (interfaces) that the storage and cache adapters implement.
package usecase

import (
	"context"
	"time"

	"expense-tracker/internal/ledger/domain"
)

// ReportSnapshot is everything a summary is built from, read in ONE database
// snapshot (REPEATABLE READ), together with the owner's report version that
// belongs to exactly that data.
type ReportSnapshot struct {
	Version  int64
	Spending []domain.CategorySpending
	Budgets  []domain.Budget
}

// Repository is the persistent storage port.
//
// Report version: every write that changes a user's report (new transaction,
// budget upsert) increments report_versions.version for that user in the SAME
// database transaction as the write. A cached report is stored under the
// version it was computed from, so a write makes old cache keys unreachable
// atomically with the commit — there is no separate "invalidate" step that
// could fail.
type Repository interface {
	ListTransactions(ctx context.Context, userID int64, f domain.TransactionFilter) ([]domain.Transaction, error)
	// UpsertBudget writes the budget and bumps the report version in one transaction.
	UpsertBudget(ctx context.Context, b domain.Budget) (domain.Budget, error)
	ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error)

	// ReportVersion returns the current report version of the user (0 if none).
	ReportVersion(ctx context.Context, userID int64) (int64, error)
	// ReportSnapshot reads version, spending and budgets in one REPEATABLE READ
	// read-only transaction, so Version describes exactly this data.
	ReportSnapshot(ctx context.Context, userID int64, p domain.Period) (ReportSnapshot, error)

	// InCategoryTx runs fn inside a DB transaction that holds an exclusive
	// advisory lock for (userID, category). "Check budget + insert" is atomic
	// across all Ledger instances, not only inside one process.
	InCategoryTx(ctx context.Context, userID int64, category string, fn func(ctx context.Context, tx TxRepository) error) error
}

// TxRepository is the subset of storage available inside InCategoryTx.
type TxRepository interface {
	// GetBudget returns nil, nil when the category has no budget.
	GetBudget(ctx context.Context, userID int64, category string) (*domain.Budget, error)
	// SpentInRange sums expenses for the category in [from, to).
	SpentInRange(ctx context.Context, userID int64, category string, from, to time.Time) (domain.Money, error)
	// InsertTransaction stores the expense and bumps the owner's report version
	// in the same transaction.
	InsertTransaction(ctx context.Context, t domain.NewTransaction) (domain.Transaction, error)
}

// ReportCache caches summaries per user, report version and period.
// Implementations must degrade: any cache problem is a miss, never a failure
// of the request.
type ReportCache interface {
	// Get returns nil, nil on cache miss.
	Get(ctx context.Context, userID, version int64, p domain.Period) (*domain.Summary, error)
	Set(ctx context.Context, userID, version int64, p domain.Period, s domain.Summary) error
}

// BudgetCache caches the budget list of a user (key budgets:all:<user>).
type BudgetCache interface {
	// Get returns ok=false on cache miss; an empty cached list is a hit.
	Get(ctx context.Context, userID int64) (budgets []domain.Budget, ok bool, err error)
	Set(ctx context.Context, userID int64, budgets []domain.Budget) error
	// Invalidate deletes the cached list (DEL) after a budget is written.
	Invalidate(ctx context.Context, userID int64) error
}

// NoopBudgetCache disables budget caching.
type NoopBudgetCache struct{}

func (NoopBudgetCache) Get(context.Context, int64) ([]domain.Budget, bool, error) {
	return nil, false, nil
}
func (NoopBudgetCache) Set(context.Context, int64, []domain.Budget) error { return nil }
func (NoopBudgetCache) Invalidate(context.Context, int64) error           { return nil }

// NoopCache disables report caching.
type NoopCache struct{}

func (NoopCache) Get(context.Context, int64, int64, domain.Period) (*domain.Summary, error) {
	return nil, nil
}
func (NoopCache) Set(context.Context, int64, int64, domain.Period, domain.Summary) error { return nil }
