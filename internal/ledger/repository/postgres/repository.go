// Package postgres implements Ledger storage on PostgreSQL (pgx).
package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"expense-tracker/internal/ledger/domain"
	"expense-tracker/internal/ledger/usecase"
)

// bumpVersionSQL increments the owner's report version. It must run in the
// same transaction as the write it describes.
const bumpVersionSQL = `INSERT INTO report_versions (user_id, version) VALUES ($1, 1)
	ON CONFLICT (user_id) DO UPDATE SET version = report_versions.version + 1`

// Repository implements usecase.Repository.
type Repository struct {
	pool *pgxpool.Pool
}

var _ usecase.Repository = (*Repository)(nil)

func New(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

// InCategoryTx takes a transaction-scoped advisory lock per (user, category).
func (r *Repository) InCategoryTx(ctx context.Context, userID int64, category string, fn func(context.Context, usecase.TxRepository) error) error {
	return pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		lockKey := fmt.Sprintf("%d:%s", userID, category)
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey); err != nil {
			return fmt.Errorf("advisory lock: %w", err)
		}
		return fn(ctx, txRepo{tx: tx})
	})
}

type txRepo struct{ tx pgx.Tx }

func (t txRepo) GetBudget(ctx context.Context, userID int64, category string) (*domain.Budget, error) {
	var b domain.Budget
	var limit int64
	err := t.tx.QueryRow(ctx,
		`SELECT user_id, category, limit_cents, updated_at FROM budgets WHERE user_id = $1 AND category = $2`,
		userID, category).Scan(&b.UserID, &b.Category, &limit, &b.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	b.Limit = domain.Money(limit)
	return &b, nil
}

func (t txRepo) SpentInRange(ctx context.Context, userID int64, category string, from, to time.Time) (domain.Money, error) {
	var sum int64
	err := t.tx.QueryRow(ctx,
		`SELECT COALESCE(SUM(amount_cents), 0)::BIGINT FROM transactions
		 WHERE user_id = $1 AND category = $2 AND occurred_on >= $3 AND occurred_on < $4`,
		userID, category, from, to).Scan(&sum)
	return domain.Money(sum), err
}

func (t txRepo) InsertTransaction(ctx context.Context, n domain.NewTransaction) (domain.Transaction, error) {
	out := domain.Transaction{
		UserID: n.UserID, Amount: n.Amount, Category: n.Category, Description: n.Description, Date: n.Date,
	}
	err := t.tx.QueryRow(ctx,
		`INSERT INTO transactions (user_id, amount_cents, category, description, occurred_on)
		 VALUES ($1, $2, $3, $4, $5) RETURNING id, created_at`,
		n.UserID, int64(n.Amount), n.Category, n.Description, n.Date).Scan(&out.ID, &out.CreatedAt)
	if err != nil {
		return out, err
	}
	if _, err := t.tx.Exec(ctx, bumpVersionSQL, n.UserID); err != nil {
		return out, fmt.Errorf("bump report version: %w", err)
	}
	return out, nil
}

// ListTransactions supports filtering by period and category with pagination.
func (r *Repository) ListTransactions(ctx context.Context, userID int64, f domain.TransactionFilter) ([]domain.Transaction, error) {
	var sb strings.Builder
	args := []any{userID}
	sb.WriteString(`SELECT id, user_id, amount_cents, category, description, occurred_on, created_at
		FROM transactions WHERE user_id = $1`)
	if f.From != nil {
		args = append(args, *f.From)
		fmt.Fprintf(&sb, " AND occurred_on >= $%d", len(args))
	}
	if f.To != nil {
		args = append(args, *f.To)
		fmt.Fprintf(&sb, " AND occurred_on <= $%d", len(args))
	}
	if f.Category != "" {
		args = append(args, f.Category)
		fmt.Fprintf(&sb, " AND category = $%d", len(args))
	}
	args = append(args, f.Limit, f.Offset)
	fmt.Fprintf(&sb, " ORDER BY occurred_on DESC, id DESC LIMIT $%d OFFSET $%d", len(args)-1, len(args))

	rows, err := r.pool.Query(ctx, sb.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	txs := make([]domain.Transaction, 0)
	for rows.Next() {
		var t domain.Transaction
		var amount int64
		if err := rows.Scan(&t.ID, &t.UserID, &amount, &t.Category, &t.Description, &t.Date, &t.CreatedAt); err != nil {
			return nil, err
		}
		t.Amount = domain.Money(amount)
		txs = append(txs, t)
	}
	return txs, rows.Err()
}

// UpsertBudget inserts or updates the limit for (user, category) and bumps the
// report version in the same transaction.
func (r *Repository) UpsertBudget(ctx context.Context, b domain.Budget) (domain.Budget, error) {
	err := pgx.BeginFunc(ctx, r.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx,
			`INSERT INTO budgets (user_id, category, limit_cents) VALUES ($1, $2, $3)
			 ON CONFLICT (user_id, category)
			 DO UPDATE SET limit_cents = EXCLUDED.limit_cents, updated_at = now()
			 RETURNING updated_at`,
			b.UserID, b.Category, int64(b.Limit)).Scan(&b.UpdatedAt); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, bumpVersionSQL, b.UserID)
		return err
	})
	return b, err
}

// ReportVersion is a primary-key lookup; 0 when the user has never written.
func (r *Repository) ReportVersion(ctx context.Context, userID int64) (int64, error) {
	var v int64
	err := r.pool.QueryRow(ctx, `SELECT version FROM report_versions WHERE user_id = $1`, userID).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	return v, err
}

// ReportSnapshot reads the version, the aggregates and the budgets in one
// REPEATABLE READ read-only transaction. All three queries see the same
// snapshot, so a write committed in between cannot make the version newer
// than the data (or the other way round).
func (r *Repository) ReportSnapshot(ctx context.Context, userID int64, p domain.Period) (usecase.ReportSnapshot, error) {
	var snap usecase.ReportSnapshot
	err := pgx.BeginTxFunc(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT version FROM report_versions WHERE user_id = $1`, userID).Scan(&snap.Version)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if snap.Spending, err = spendingByCategory(ctx, tx, userID, p); err != nil {
			return err
		}
		snap.Budgets, err = listBudgets(ctx, tx, userID)
		return err
	})
	return snap, err
}

func (r *Repository) ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error) {
	return listBudgets(ctx, r.pool, userID)
}

// querier is satisfied by *pgxpool.Pool and pgx.Tx.
type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func listBudgets(ctx context.Context, q querier, userID int64) ([]domain.Budget, error) {
	rows, err := q.Query(ctx,
		`SELECT user_id, category, limit_cents, updated_at FROM budgets WHERE user_id = $1 ORDER BY category`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Budget, 0)
	for rows.Next() {
		var b domain.Budget
		var limit int64
		if err := rows.Scan(&b.UserID, &b.Category, &limit, &b.UpdatedAt); err != nil {
			return nil, err
		}
		b.Limit = domain.Money(limit)
		out = append(out, b)
	}
	return out, rows.Err()
}

func spendingByCategory(ctx context.Context, q querier, userID int64, p domain.Period) ([]domain.CategorySpending, error) {
	rows, err := q.Query(ctx,
		`SELECT category, SUM(amount_cents)::BIGINT, COUNT(*)
		 FROM transactions WHERE user_id = $1 AND occurred_on BETWEEN $2 AND $3
		 GROUP BY category`, userID, p.From, p.To)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.CategorySpending
	for rows.Next() {
		var cs domain.CategorySpending
		var spent, count int64
		if err := rows.Scan(&cs.Category, &spent, &count); err != nil {
			return nil, err
		}
		cs.Spent, cs.Count = domain.Money(spent), int(count)
		out = append(out, cs)
	}
	return out, rows.Err()
}
