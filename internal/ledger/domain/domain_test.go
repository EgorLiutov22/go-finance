package domain

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func d(s string) time.Time {
	t, err := time.Parse(DateLayout, s)
	if err != nil {
		panic(err)
	}
	return t
}

func TestNewTransactionValidate(t *testing.T) {
	valid := NewTransaction{UserID: 1, Amount: 1000, Category: "food", Date: d("2026-03-01")}
	tests := []struct {
		name      string
		mutate    func(*NewTransaction)
		wantField string
	}{
		{"valid", func(*NewTransaction) {}, ""},
		{"zero amount", func(n *NewTransaction) { n.Amount = 0 }, "amount"},
		{"negative amount", func(n *NewTransaction) { n.Amount = -5 }, "amount"},
		{"empty category", func(n *NewTransaction) { n.Category = "" }, "category"},
		{"long category", func(n *NewTransaction) { n.Category = strings.Repeat("я", 65) }, "category"},
		{"long description", func(n *NewTransaction) { n.Description = strings.Repeat("x", 501) }, "description"},
		{"no date", func(n *NewTransaction) { n.Date = time.Time{} }, "date"},
		{"ancient date", func(n *NewTransaction) { n.Date = d("1999-12-31") }, "date"},
		{"no user", func(n *NewTransaction) { n.UserID = 0 }, "user_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := valid
			tt.mutate(&n)
			err := n.Validate()
			if tt.wantField == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			var ve *ValidationError
			if !errors.As(err, &ve) || !errors.Is(err, ErrValidation) {
				t.Fatalf("expected ValidationError, got %v", err)
			}
			if _, ok := ve.Fields[tt.wantField]; !ok {
				t.Fatalf("expected field %q in %v", tt.wantField, ve.Fields)
			}
		})
	}
}

func TestNormalize(t *testing.T) {
	n := NewTransaction{Category: "  Продукты   и  Кафе ", Description: "  обед ", Date: time.Date(2026, 3, 5, 18, 30, 0, 0, time.FixedZone("YEKT", 5*3600))}.Normalize()
	if n.Category != "продукты и кафе" {
		t.Fatalf("category = %q", n.Category)
	}
	if n.Description != "обед" {
		t.Fatalf("description = %q", n.Description)
	}
	if n.Date.Format(DateLayout) != "2026-03-05" || n.Date.Hour() != 0 {
		t.Fatalf("date = %v", n.Date)
	}
}

func TestCheckBudget(t *testing.T) {
	b := &Budget{Category: "food", Limit: 10000}
	tests := []struct {
		name    string
		budget  *Budget
		spent   Money
		amount  Money
		wantErr bool
	}{
		{"no budget", nil, 1_000_000, 1, false},
		{"under limit", b, 5000, 4000, false},
		{"exactly at limit", b, 6000, 4000, false},
		{"over limit by one kopeck", b, 6000, 4001, true},
		{"already over", b, 12000, 1, true},
		{"single tx bigger than limit", b, 0, 10001, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckBudget(tt.budget, tt.spent, tt.amount)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				var be *BudgetExceededError
				if !errors.As(err, &be) || !errors.Is(err, ErrBudgetExceeded) {
					t.Fatalf("expected BudgetExceededError, got %T", err)
				}
				if !strings.Contains(err.Error(), "food") {
					t.Fatalf("message should mention category: %v", err)
				}
			}
		})
	}
}

func TestMonthBounds(t *testing.T) {
	tests := []struct{ in, from, to string }{
		{"2026-03-15", "2026-03-01", "2026-04-01"},
		{"2026-12-31", "2026-12-01", "2027-01-01"},
		{"2024-02-29", "2024-02-01", "2024-03-01"},
	}
	for _, tt := range tests {
		f, to := MonthBounds(d(tt.in))
		if f.Format(DateLayout) != tt.from || to.Format(DateLayout) != tt.to {
			t.Fatalf("MonthBounds(%s) = %s..%s", tt.in, f.Format(DateLayout), to.Format(DateLayout))
		}
	}
}

func TestParsePeriod(t *testing.T) {
	tests := []struct {
		from, to   string
		wantErr    bool
		wantMonths int
	}{
		{"2026-01-01", "2026-01-31", false, 1},
		{"2026-01-15", "2026-03-02", false, 3},
		{"2025-12-01", "2026-01-31", false, 2},
		{"2026-01-01", "2026-01-01", false, 1},
		{"2026-02-01", "2026-01-01", true, 0},
		{"2026-1-1", "2026-01-31", true, 0},
		{"", "", true, 0},
		{"2000-01-01", "2026-01-01", true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.from+"_"+tt.to, func(t *testing.T) {
			p, err := ParsePeriod(tt.from, tt.to)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && p.Months() != tt.wantMonths {
				t.Fatalf("months = %d, want %d", p.Months(), tt.wantMonths)
			}
		})
	}
}

func TestBuildSummary(t *testing.T) {
	p := Period{From: d("2026-03-01"), To: d("2026-03-31")}
	spending := []CategorySpending{
		{Category: "food", Spent: 12000, Count: 3},
		{Category: "taxi", Spent: 3000, Count: 2},
		{Category: "fun", Spent: 5000, Count: 1},
	}
	budgets := []Budget{
		{Category: "food", Limit: 10000},
		{Category: "taxi", Limit: 6000},
		{Category: "health", Limit: 2000},
	}
	s := BuildSummary(p, spending, budgets)

	if s.Total != 20000 || s.TransactionsCount != 6 {
		t.Fatalf("total = %d, count = %d", s.Total, s.TransactionsCount)
	}
	if s.TotalBudget != 18000 {
		t.Fatalf("total budget = %d", s.TotalBudget)
	}
	// Budgeted spending: food 12000 + taxi 3000 + health 0 = 15000 of 18000.
	if s.BudgetUsedPercent != 83.33 {
		t.Fatalf("budget used = %v", s.BudgetUsedPercent)
	}
	wantOrder := []string{"food", "fun", "taxi", "health"}
	if len(s.Categories) != len(wantOrder) {
		t.Fatalf("categories = %+v", s.Categories)
	}
	for i, c := range s.Categories {
		if c.Category != wantOrder[i] {
			t.Fatalf("order[%d] = %s, want %s", i, c.Category, wantOrder[i])
		}
	}
	byCat := map[string]CategoryReport{}
	for _, c := range s.Categories {
		byCat[c.Category] = c
	}
	tests := []struct {
		cat       string
		hasBudget bool
		percent   float64
		exceeded  bool
	}{
		{"food", true, 120, true},
		{"taxi", true, 50, false},
		{"fun", false, 0, false},
		{"health", true, 0, false},
	}
	for _, tt := range tests {
		c := byCat[tt.cat]
		if c.HasBudget != tt.hasBudget || c.BudgetUsedPercent != tt.percent || c.Exceeded != tt.exceeded {
			t.Fatalf("%s: %+v", tt.cat, c)
		}
	}
}

func TestBuildSummaryMultiMonthBudget(t *testing.T) {
	p := Period{From: d("2026-01-01"), To: d("2026-03-31")}
	s := BuildSummary(p, []CategorySpending{{Category: "food", Spent: 25000, Count: 5}}, []Budget{{Category: "food", Limit: 10000}})
	if s.Categories[0].Budget != 30000 || s.Categories[0].Exceeded {
		t.Fatalf("3-month budget should be 30000: %+v", s.Categories[0])
	}
}

func TestBuildSummaryEmpty(t *testing.T) {
	s := BuildSummary(Period{From: d("2026-01-01"), To: d("2026-01-31")}, nil, nil)
	if s.Total != 0 || len(s.Categories) != 0 || s.BudgetUsedPercent != 0 {
		t.Fatalf("unexpected %+v", s)
	}
}
