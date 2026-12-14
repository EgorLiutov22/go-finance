package domain

import (
	"math"
	"sort"
	"time"
)

// MaxPeriodDays caps report periods to keep queries cheap.
const MaxPeriodDays = 366 * 5

// Period is an inclusive date range.
type Period struct {
	From time.Time
	To   time.Time
}

// ParsePeriod parses and validates from/to in YYYY-MM-DD.
func ParsePeriod(from, to string) (Period, error) {
	v := validator{}
	f, err := ParseDate(from)
	if err != nil {
		v.add("from", "must be a date in YYYY-MM-DD format")
	}
	t, err := ParseDate(to)
	if err != nil {
		v.add("to", "must be a date in YYYY-MM-DD format")
	}
	if len(v) == 0 {
		if t.Before(f) {
			v.add("to", "must not be before from")
		} else if t.Sub(f) > MaxPeriodDays*24*time.Hour {
			v.add("to", "period must be at most 5 years")
		}
	}
	if err := v.err(); err != nil {
		return Period{}, err
	}
	return Period{From: f, To: t}, nil
}

// Months returns how many calendar months the period touches. A monthly
// budget is multiplied by this number to get the budget for the period.
func (p Period) Months() int {
	return (p.To.Year()-p.From.Year())*12 + int(p.To.Month()-p.From.Month()) + 1
}

// CategorySpending is an aggregate row from storage.
type CategorySpending struct {
	Category string
	Spent    Money
	Count    int
}

// CategoryReport is one line of the summary.
type CategoryReport struct {
	Category          string
	Spent             Money
	Count             int
	Budget            Money
	HasBudget         bool
	BudgetUsedPercent float64
	Exceeded          bool
}

// Summary is the spending report for a period.
type Summary struct {
	From              time.Time
	To                time.Time
	Total             Money
	TransactionsCount int
	TotalBudget       Money
	BudgetUsedPercent float64
	Categories        []CategoryReport
}

// BuildSummary combines aggregates and budgets into a report. Categories
// that have a budget but no spending are included with zero spent.
func BuildSummary(p Period, spending []CategorySpending, budgets []Budget) Summary {
	months := Money(p.Months())
	byCat := make(map[string]*CategoryReport)
	order := make([]string, 0, len(spending)+len(budgets))

	get := func(cat string) *CategoryReport {
		if r, ok := byCat[cat]; ok {
			return r
		}
		r := &CategoryReport{Category: cat}
		byCat[cat] = r
		order = append(order, cat)
		return r
	}

	s := Summary{From: p.From, To: p.To}
	for _, sp := range spending {
		r := get(sp.Category)
		r.Spent += sp.Spent
		r.Count += sp.Count
		s.Total += sp.Spent
		s.TransactionsCount += sp.Count
	}
	var spentWithinBudgeted Money
	for _, b := range budgets {
		r := get(b.Category)
		r.HasBudget = true
		r.Budget = b.Limit * months
		s.TotalBudget += r.Budget
	}

	s.Categories = make([]CategoryReport, 0, len(order))
	for _, cat := range order {
		r := byCat[cat]
		if r.HasBudget {
			r.BudgetUsedPercent = percent(r.Spent, r.Budget)
			r.Exceeded = r.Spent > r.Budget
			spentWithinBudgeted += r.Spent
		}
		s.Categories = append(s.Categories, *r)
	}
	s.BudgetUsedPercent = percent(spentWithinBudgeted, s.TotalBudget)

	sort.SliceStable(s.Categories, func(i, j int) bool {
		a, b := s.Categories[i], s.Categories[j]
		if a.Spent != b.Spent {
			return a.Spent > b.Spent
		}
		return a.Category < b.Category
	})
	return s
}

func percent(part, whole Money) float64 {
	if whole <= 0 {
		return 0
	}
	return math.Round(float64(part)/float64(whole)*10000) / 100
}
