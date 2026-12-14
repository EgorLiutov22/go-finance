package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"expense-tracker/pkg/money"
)

const dateLayout = "2006-01-02"

// Amount accepts a JSON number (1500.5) or string ("1 500,50") and stores kopecks.
type Amount struct {
	Cents int64
	Set   bool
}

func (a *Amount) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if string(b) == "null" {
		return nil
	}
	var cents int64
	var err error
	if len(b) > 0 && b[0] == '"' {
		var s string
		if err = json.Unmarshal(b, &s); err != nil {
			return err
		}
		cents, err = money.Parse(s)
	} else {
		var f float64
		if err = json.Unmarshal(b, &f); err != nil {
			return errors.New("amount must be a number")
		}
		cents, err = money.FromFloat(f)
	}
	if err != nil {
		return err
	}
	a.Cents, a.Set = cents, true
	return nil
}

// ---- requests ----

type credentialsRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type transactionRequest struct {
	Amount      Amount `json:"amount"`
	Category    string `json:"category"`
	Description string `json:"description"`
	Date        string `json:"date"`
}

type budgetRequest struct {
	Category string `json:"category"`
	Limit    Amount `json:"limit"`
}

type bulkRequest struct {
	Items []transactionRequest `json:"items"`
}

// validate returns field errors and the normalized backend input.
// An empty date means "today".
func (t transactionRequest) validate(now time.Time) (TransactionInput, map[string]string) {
	fields := map[string]string{}
	if !t.Amount.Set {
		fields["amount"] = "is required"
	} else if t.Amount.Cents <= 0 {
		fields["amount"] = "must be greater than 0"
	}
	cat := strings.TrimSpace(t.Category)
	if cat == "" {
		fields["category"] = "is required"
	} else if utf8.RuneCountInString(cat) > 64 {
		fields["category"] = "must be at most 64 characters"
	}
	if utf8.RuneCountInString(t.Description) > 500 {
		fields["description"] = "must be at most 500 characters"
	}
	date := strings.TrimSpace(t.Date)
	if date == "" {
		date = now.Format(dateLayout)
	} else if _, err := time.Parse(dateLayout, date); err != nil {
		fields["date"] = "must be a date in YYYY-MM-DD format"
	}
	return TransactionInput{
		AmountCents: t.Amount.Cents,
		Category:    cat,
		Description: strings.TrimSpace(t.Description),
		Date:        date,
	}, fields
}

func (b budgetRequest) validate() map[string]string {
	fields := map[string]string{}
	cat := strings.TrimSpace(b.Category)
	if cat == "" {
		fields["category"] = "is required"
	} else if utf8.RuneCountInString(cat) > 64 {
		fields["category"] = "must be at most 64 characters"
	}
	if !b.Limit.Set {
		fields["limit"] = "is required"
	} else if b.Limit.Cents <= 0 {
		fields["limit"] = "must be greater than 0"
	}
	return fields
}

// ---- responses ----

type transactionResponse struct {
	ID          int64   `json:"id"`
	Amount      float64 `json:"amount"`
	Category    string  `json:"category"`
	Description string  `json:"description"`
	Date        string  `json:"date"`
	CreatedAt   string  `json:"created_at,omitempty"`
}

func toTransactionResponse(t Transaction) transactionResponse {
	return transactionResponse{
		ID: t.ID, Amount: money.ToFloat(t.AmountCents), Category: t.Category,
		Description: t.Description, Date: t.Date, CreatedAt: t.CreatedAt,
	}
}

type budgetResponse struct {
	Category  string  `json:"category"`
	Limit     float64 `json:"limit"`
	UpdatedAt string  `json:"updated_at,omitempty"`
}

type categorySummaryResponse struct {
	Category          string   `json:"category"`
	Spent             float64  `json:"spent"`
	TransactionsCount int      `json:"transactions_count"`
	Budget            *float64 `json:"budget"`
	BudgetUsedPercent *float64 `json:"budget_used_percent"`
	Exceeded          bool     `json:"exceeded"`
}

type summaryResponse struct {
	From              string                    `json:"from"`
	To                string                    `json:"to"`
	Total             float64                   `json:"total"`
	TransactionsCount int                       `json:"transactions_count"`
	TotalBudget       float64                   `json:"total_budget"`
	BudgetUsedPercent float64                   `json:"budget_used_percent"`
	Categories        []categorySummaryResponse `json:"categories"`
	Cached            bool                      `json:"cached"`
}

func toSummaryResponse(s Summary) summaryResponse {
	out := summaryResponse{
		From: s.From, To: s.To, Total: money.ToFloat(s.TotalCents),
		TransactionsCount: s.TransactionsCount, TotalBudget: money.ToFloat(s.TotalBudgetCents),
		BudgetUsedPercent: s.BudgetUsedPercent, Cached: s.Cached,
		Categories: make([]categorySummaryResponse, 0, len(s.Categories)),
	}
	for _, c := range s.Categories {
		cr := categorySummaryResponse{
			Category: c.Category, Spent: money.ToFloat(c.SpentCents),
			TransactionsCount: c.TransactionsCount, Exceeded: c.Exceeded,
		}
		if c.HasBudget {
			b, p := money.ToFloat(c.BudgetCents), c.BudgetUsedPercent
			cr.Budget, cr.BudgetUsedPercent = &b, &p
		}
		out.Categories = append(out.Categories, cr)
	}
	return out
}

type rowErrorResponse struct {
	Row     int    `json:"row"`
	Message string `json:"message"`
}

type importResponse struct {
	Total   int                `json:"total"`
	Created int                `json:"created"`
	Failed  int                `json:"failed"`
	Errors  []rowErrorResponse `json:"errors"`
}

func toImportResponse(r ImportResult) importResponse {
	out := importResponse{Total: r.Total, Created: r.Created, Failed: r.Failed, Errors: make([]rowErrorResponse, 0, len(r.Errors))}
	for _, e := range r.Errors {
		out.Errors = append(out.Errors, rowErrorResponse{Row: e.Row, Message: e.Message})
	}
	return out
}
