package domain

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"expense-tracker/pkg/money"
)

var (
	ErrValidation     = errors.New("validation failed")
	ErrBudgetExceeded = errors.New("budget exceeded")
	ErrNotFound       = errors.New("not found")
)

// ValidationError carries per-field messages.
type ValidationError struct {
	Fields map[string]string
}

func (e *ValidationError) Error() string {
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+": "+e.Fields[k])
	}
	return "validation failed: " + strings.Join(parts, "; ")
}

func (e *ValidationError) Is(target error) bool { return target == ErrValidation }

// validator collects field errors.
type validator map[string]string

func (v validator) add(field, msg string) {
	if _, ok := v[field]; !ok {
		v[field] = msg
	}
}

func (v validator) err() error {
	if len(v) == 0 {
		return nil
	}
	return &ValidationError{Fields: v}
}

// BudgetExceededError explains why a transaction was rejected.
type BudgetExceededError struct {
	Category  string
	Limit     Money
	Spent     Money
	Attempted Money
}

func (e *BudgetExceededError) Error() string {
	return fmt.Sprintf("budget exceeded for category %q: limit %s, already spent %s, attempted %s, available %s",
		e.Category, money.Format(int64(e.Limit)), money.Format(int64(e.Spent)),
		money.Format(int64(e.Attempted)), money.Format(int64(max(e.Limit-e.Spent, 0))))
}

func (e *BudgetExceededError) Is(target error) bool { return target == ErrBudgetExceeded }
