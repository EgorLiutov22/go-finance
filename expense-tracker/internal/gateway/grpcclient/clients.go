package grpcclient

import (
	"context"

	authv1 "expense-tracker/gen/auth/v1"
	ledgerv1 "expense-tracker/gen/ledger/v1"
	"expense-tracker/internal/gateway/httpapi"
)

// Ledger implements httpapi.LedgerClient over gRPC.
type Ledger struct{ c ledgerv1.LedgerServiceClient }

var _ httpapi.LedgerClient = (*Ledger)(nil)

func NewLedger(c ledgerv1.LedgerServiceClient) *Ledger { return &Ledger{c: c} }

func (l *Ledger) CreateTransaction(ctx context.Context, userID int64, in httpapi.TransactionInput) (httpapi.Transaction, error) {
	resp, err := l.c.CreateTransaction(ctx, toPBCreate(userID, in))
	if err != nil {
		return httpapi.Transaction{}, MapError(err)
	}
	return fromPBTransaction(resp), nil
}

func (l *Ledger) ListTransactions(ctx context.Context, userID int64, f httpapi.TransactionFilter) ([]httpapi.Transaction, error) {
	resp, err := l.c.ListTransactions(ctx, &ledgerv1.ListTransactionsRequest{
		UserId: userID, From: f.From, To: f.To, Category: f.Category,
		Limit: int32(f.Limit), Offset: int32(f.Offset),
	})
	if err != nil {
		return nil, MapError(err)
	}
	out := make([]httpapi.Transaction, 0, len(resp.GetTransactions()))
	for _, t := range resp.GetTransactions() {
		out = append(out, fromPBTransaction(t))
	}
	return out, nil
}

func (l *Ledger) UpsertBudget(ctx context.Context, userID int64, category string, limitCents int64) (httpapi.Budget, error) {
	resp, err := l.c.UpsertBudget(ctx, &ledgerv1.UpsertBudgetRequest{UserId: userID, Category: category, LimitCents: limitCents})
	if err != nil {
		return httpapi.Budget{}, MapError(err)
	}
	return httpapi.Budget{Category: resp.GetCategory(), LimitCents: resp.GetLimitCents(), UpdatedAt: resp.GetUpdatedAt()}, nil
}

func (l *Ledger) ListBudgets(ctx context.Context, userID int64) ([]httpapi.Budget, error) {
	resp, err := l.c.ListBudgets(ctx, &ledgerv1.ListBudgetsRequest{UserId: userID})
	if err != nil {
		return nil, MapError(err)
	}
	out := make([]httpapi.Budget, 0, len(resp.GetBudgets()))
	for _, b := range resp.GetBudgets() {
		out = append(out, httpapi.Budget{Category: b.GetCategory(), LimitCents: b.GetLimitCents(), UpdatedAt: b.GetUpdatedAt()})
	}
	return out, nil
}

func (l *Ledger) Summary(ctx context.Context, userID int64, from, to string) (httpapi.Summary, error) {
	resp, err := l.c.GetSummary(ctx, &ledgerv1.GetSummaryRequest{UserId: userID, From: from, To: to})
	if err != nil {
		return httpapi.Summary{}, MapError(err)
	}
	s := httpapi.Summary{
		From: resp.GetFrom(), To: resp.GetTo(), TotalCents: resp.GetTotalCents(),
		TransactionsCount: int(resp.GetTransactionsCount()), TotalBudgetCents: resp.GetTotalBudgetCents(),
		BudgetUsedPercent: resp.GetBudgetUsedPercent(), Cached: resp.GetCached(),
	}
	for _, c := range resp.GetCategories() {
		s.Categories = append(s.Categories, httpapi.CategorySummary{
			Category: c.GetCategory(), SpentCents: c.GetSpentCents(), TransactionsCount: int(c.GetTransactionsCount()),
			BudgetCents: c.GetBudgetCents(), HasBudget: c.GetHasBudget(),
			BudgetUsedPercent: c.GetBudgetUsedPercent(), Exceeded: c.GetExceeded(),
		})
	}
	return s, nil
}

func (l *Ledger) ExportCSV(ctx context.Context, userID int64, f httpapi.TransactionFilter) ([]byte, error) {
	resp, err := l.c.ExportTransactionsCSV(ctx, &ledgerv1.ExportTransactionsCSVRequest{
		UserId: userID, From: f.From, To: f.To, Category: f.Category,
	})
	if err != nil {
		return nil, MapError(err)
	}
	return resp.GetContent(), nil
}

func (l *Ledger) ImportCSV(ctx context.Context, userID int64, content []byte) (httpapi.ImportResult, error) {
	resp, err := l.c.ImportTransactionsCSV(ctx, &ledgerv1.ImportTransactionsCSVRequest{UserId: userID, Content: content})
	if err != nil {
		return httpapi.ImportResult{}, MapError(err)
	}
	return fromPBImport(resp), nil
}

func (l *Ledger) BulkCreate(ctx context.Context, userID int64, items []httpapi.TransactionInput) (httpapi.ImportResult, error) {
	req := &ledgerv1.BulkCreateTransactionsRequest{UserId: userID, Items: make([]*ledgerv1.CreateTransactionRequest, 0, len(items))}
	for _, it := range items {
		req.Items = append(req.Items, toPBCreate(userID, it))
	}
	resp, err := l.c.BulkCreateTransactions(ctx, req)
	if err != nil {
		return httpapi.ImportResult{}, MapError(err)
	}
	return fromPBImport(resp), nil
}

func toPBCreate(userID int64, in httpapi.TransactionInput) *ledgerv1.CreateTransactionRequest {
	return &ledgerv1.CreateTransactionRequest{
		UserId: userID, AmountCents: in.AmountCents, Category: in.Category,
		Description: in.Description, Date: in.Date,
	}
}

func fromPBTransaction(t *ledgerv1.Transaction) httpapi.Transaction {
	return httpapi.Transaction{
		ID: t.GetId(), AmountCents: t.GetAmountCents(), Category: t.GetCategory(),
		Description: t.GetDescription(), Date: t.GetDate(), CreatedAt: t.GetCreatedAt(),
	}
}

func fromPBImport(r *ledgerv1.ImportResult) httpapi.ImportResult {
	out := httpapi.ImportResult{Total: int(r.GetTotal()), Created: int(r.GetCreated()), Failed: int(r.GetFailed())}
	for _, e := range r.GetErrors() {
		out.Errors = append(out.Errors, httpapi.RowError{Row: int(e.GetRow()), Message: e.GetMessage()})
	}
	return out
}

// Auth implements httpapi.AuthClient over gRPC.
type Auth struct{ c authv1.AuthServiceClient }

var _ httpapi.AuthClient = (*Auth)(nil)

func NewAuth(c authv1.AuthServiceClient) *Auth { return &Auth{c: c} }

func (a *Auth) Register(ctx context.Context, email, password string) (int64, error) {
	resp, err := a.c.Register(ctx, &authv1.RegisterRequest{Email: email, Password: password})
	if err != nil {
		return 0, MapError(err)
	}
	return resp.GetUserId(), nil
}

func (a *Auth) Login(ctx context.Context, email, password string) (httpapi.LoginResult, error) {
	resp, err := a.c.Login(ctx, &authv1.LoginRequest{Email: email, Password: password})
	if err != nil {
		return httpapi.LoginResult{}, MapError(err)
	}
	return httpapi.LoginResult{
		AccessToken: resp.GetAccessToken(), TokenType: resp.GetTokenType(),
		ExpiresAt: resp.GetExpiresAt(), UserID: resp.GetUserId(),
	}, nil
}
