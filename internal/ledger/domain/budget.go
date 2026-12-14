package domain

import (
	"time"

	"expense-tracker/pkg/money"
)

// Budget is a monthly spending limit for one category.
type Budget struct {
	UserID    int64
	Category  string
	Limit     Money
	UpdatedAt time.Time
}

// Normalize prepares user input.
func (b Budget) Normalize() Budget {
	b.Category = NormalizeCategory(b.Category)
	return b
}

// Validate checks budget invariants.
func (b Budget) Validate() error {
	v := validator{}
	if b.UserID <= 0 {
		v.add("user_id", "must be positive")
	}
	validateCategory(v, b.Category)
	if b.Limit <= 0 {
		v.add("limit", "must be greater than 0")
	} else if int64(b.Limit) > money.MaxCents {
		v.add("limit", "is too large")
	}
	return v.err()
}

// CheckBudget is the core business rule: a transaction is rejected when the
// already spent amount in the month plus the new amount exceeds the limit.
// A nil budget means "no limit for this category".
func CheckBudget(b *Budget, spent, amount Money) error {
	if b == nil {
		return nil
	}
	if spent+amount > b.Limit {
		return &BudgetExceededError{Category: b.Category, Limit: b.Limit, Spent: spent, Attempted: amount}
	}
	return nil
}

// MonthBounds returns [first day of month, first day of next month) for t.
func MonthBounds(t time.Time) (time.Time, time.Time) {
	start := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 1, 0)
}
