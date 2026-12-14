// Package domain holds Ledger entities and pure business rules. It has no
// dependencies on transport or storage.
package domain

import (
	"strings"
	"time"
	"unicode/utf8"

	"expense-tracker/pkg/money"
)

const (
	DateLayout        = "2006-01-02"
	MaxCategoryLen    = 64
	MaxDescriptionLen = 500
)

// Money is an amount in minor units (kopecks).
type Money int64

// Transaction is a stored expense.
type Transaction struct {
	ID          int64
	UserID      int64
	Amount      Money
	Category    string
	Description string
	Date        time.Time
	CreatedAt   time.Time
}

// NewTransaction is the input for creating an expense.
type NewTransaction struct {
	UserID      int64
	Amount      Money
	Category    string
	Description string
	Date        time.Time
}

// NormalizeCategory makes "  Продукты " and "продукты" the same category.
func NormalizeCategory(c string) string {
	return strings.ToLower(strings.Join(strings.Fields(c), " "))
}

// Normalize trims text fields and drops the time-of-day part of the date.
func (n NewTransaction) Normalize() NewTransaction {
	n.Category = NormalizeCategory(n.Category)
	n.Description = strings.TrimSpace(n.Description)
	if !n.Date.IsZero() {
		y, m, d := n.Date.Date()
		n.Date = time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	}
	return n
}

// Validate checks the business invariants of a new transaction.
func (n NewTransaction) Validate() error {
	v := validator{}
	if n.UserID <= 0 {
		v.add("user_id", "must be positive")
	}
	if n.Amount <= 0 {
		v.add("amount", "must be greater than 0")
	} else if int64(n.Amount) > money.MaxCents {
		v.add("amount", "is too large")
	}
	validateCategory(v, n.Category)
	if utf8.RuneCountInString(n.Description) > MaxDescriptionLen {
		v.add("description", "must be at most 500 characters")
	}
	if n.Date.IsZero() {
		v.add("date", "is required (YYYY-MM-DD)")
	} else if n.Date.Year() < 2000 || n.Date.After(time.Now().UTC().AddDate(1, 0, 0)) {
		v.add("date", "is out of the allowed range")
	}
	return v.err()
}

func validateCategory(v validator, c string) {
	switch {
	case c == "":
		v.add("category", "is required")
	case utf8.RuneCountInString(c) > MaxCategoryLen:
		v.add("category", "must be at most 64 characters")
	}
}

// ParseDate parses YYYY-MM-DD.
func ParseDate(s string) (time.Time, error) {
	return time.Parse(DateLayout, strings.TrimSpace(s))
}

// TransactionFilter narrows a transaction listing.
type TransactionFilter struct {
	From     *time.Time
	To       *time.Time
	Category string
	Limit    int
	Offset   int
}

const (
	DefaultListLimit = 100
	MaxListLimit     = 1000
)

// Normalize applies defaults and validates the filter.
func (f TransactionFilter) Normalize() (TransactionFilter, error) {
	v := validator{}
	f.Category = NormalizeCategory(f.Category)
	if f.Limit == 0 {
		f.Limit = DefaultListLimit
	}
	if f.Limit < 0 || f.Limit > MaxListLimit {
		v.add("limit", "must be between 1 and 1000")
	}
	if f.Offset < 0 {
		v.add("offset", "must be >= 0")
	}
	if f.From != nil && f.To != nil && f.To.Before(*f.From) {
		v.add("to", "must not be before from")
	}
	return f, v.err()
}
