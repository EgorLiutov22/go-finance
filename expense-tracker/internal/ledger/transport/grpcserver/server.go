// Package grpcserver exposes the Ledger use cases over gRPC.
package grpcserver

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	ledgerv1 "expense-tracker/gen/ledger/v1"
	"expense-tracker/internal/ledger/domain"
	"expense-tracker/internal/ledger/usecase"
)

type Server struct {
	ledgerv1.UnimplementedLedgerServiceServer
	svc *usecase.Service
	log *slog.Logger
}

func New(svc *usecase.Service, log *slog.Logger) *Server {
	return &Server{svc: svc, log: log}
}

func (s *Server) CreateTransaction(ctx context.Context, req *ledgerv1.CreateTransactionRequest) (*ledgerv1.Transaction, error) {
	in, err := toNewTransaction(req)
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	in.UserID = req.GetUserId()
	tx, err := s.svc.CreateTransaction(ctx, in)
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	return toPBTransaction(tx), nil
}

func (s *Server) ListTransactions(ctx context.Context, req *ledgerv1.ListTransactionsRequest) (*ledgerv1.ListTransactionsResponse, error) {
	f, err := toFilter(req.GetFrom(), req.GetTo(), req.GetCategory())
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	f.Limit, f.Offset = int(req.GetLimit()), int(req.GetOffset())
	txs, err := s.svc.ListTransactions(ctx, req.GetUserId(), f)
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	out := &ledgerv1.ListTransactionsResponse{Transactions: make([]*ledgerv1.Transaction, 0, len(txs))}
	for _, t := range txs {
		out.Transactions = append(out.Transactions, toPBTransaction(t))
	}
	return out, nil
}

func (s *Server) UpsertBudget(ctx context.Context, req *ledgerv1.UpsertBudgetRequest) (*ledgerv1.Budget, error) {
	b, err := s.svc.UpsertBudget(ctx, domain.Budget{
		UserID: req.GetUserId(), Category: req.GetCategory(), Limit: domain.Money(req.GetLimitCents()),
	})
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	return toPBBudget(b), nil
}

func (s *Server) ListBudgets(ctx context.Context, req *ledgerv1.ListBudgetsRequest) (*ledgerv1.ListBudgetsResponse, error) {
	bs, err := s.svc.ListBudgets(ctx, req.GetUserId())
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	out := &ledgerv1.ListBudgetsResponse{Budgets: make([]*ledgerv1.Budget, 0, len(bs))}
	for _, b := range bs {
		out.Budgets = append(out.Budgets, toPBBudget(b))
	}
	return out, nil
}

func (s *Server) GetSummary(ctx context.Context, req *ledgerv1.GetSummaryRequest) (*ledgerv1.GetSummaryResponse, error) {
	p, err := domain.ParsePeriod(req.GetFrom(), req.GetTo())
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	sum, cached, err := s.svc.Summary(ctx, req.GetUserId(), p)
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	out := &ledgerv1.GetSummaryResponse{
		From:              sum.From.Format(domain.DateLayout),
		To:                sum.To.Format(domain.DateLayout),
		TotalCents:        int64(sum.Total),
		TransactionsCount: int32(sum.TransactionsCount),
		TotalBudgetCents:  int64(sum.TotalBudget),
		BudgetUsedPercent: sum.BudgetUsedPercent,
		Cached:            cached,
		Categories:        make([]*ledgerv1.CategorySummary, 0, len(sum.Categories)),
	}
	for _, c := range sum.Categories {
		out.Categories = append(out.Categories, &ledgerv1.CategorySummary{
			Category:          c.Category,
			SpentCents:        int64(c.Spent),
			TransactionsCount: int32(c.Count),
			BudgetCents:       int64(c.Budget),
			HasBudget:         c.HasBudget,
			BudgetUsedPercent: c.BudgetUsedPercent,
			Exceeded:          c.Exceeded,
		})
	}
	return out, nil
}

func (s *Server) ExportTransactionsCSV(ctx context.Context, req *ledgerv1.ExportTransactionsCSVRequest) (*ledgerv1.ExportTransactionsCSVResponse, error) {
	f, err := toFilter(req.GetFrom(), req.GetTo(), req.GetCategory())
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	data, err := s.svc.ExportCSV(ctx, req.GetUserId(), f)
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	return &ledgerv1.ExportTransactionsCSVResponse{Content: data}, nil
}

func (s *Server) ImportTransactionsCSV(ctx context.Context, req *ledgerv1.ImportTransactionsCSVRequest) (*ledgerv1.ImportResult, error) {
	res, err := s.svc.ImportCSV(ctx, req.GetUserId(), req.GetContent())
	if err != nil {
		return nil, s.toStatus(ctx, err)
	}
	return toPBImportResult(res), nil
}

func (s *Server) BulkCreateTransactions(ctx context.Context, req *ledgerv1.BulkCreateTransactionsRequest) (*ledgerv1.ImportResult, error) {
	items := make([]domain.NewTransaction, 0, len(req.GetItems()))
	var preErrs []domain.RowError
	idx := make([]int, 0, len(req.GetItems()))
	for i, it := range req.GetItems() {
		in, err := toNewTransaction(it)
		if err != nil {
			preErrs = append(preErrs, domain.RowError{Row: i + 1, Message: err.Error()})
			continue
		}
		items = append(items, in)
		idx = append(idx, i+1)
	}
	var res domain.ImportResult
	if len(items) > 0 {
		var err error
		res, err = s.svc.BulkCreate(ctx, req.GetUserId(), items)
		if err != nil && res.Total == 0 {
			return nil, s.toStatus(ctx, err)
		}
		// Map positions inside the filtered slice back to request positions.
		for i := range res.Errors {
			res.Errors[i].Row = idx[res.Errors[i].Row-1]
		}
	}
	res.Total += len(preErrs)
	res.Failed += len(preErrs)
	res.Errors = append(preErrs, res.Errors...)
	return toPBImportResult(res), nil
}

// toStatus maps domain errors to gRPC codes; the Gateway maps codes to HTTP.
func (s *Server) toStatus(ctx context.Context, err error) error {
	var ve *domain.ValidationError
	switch {
	case errors.As(err, &ve):
		return status.Error(codes.InvalidArgument, err.Error())
	case errors.Is(err, domain.ErrBudgetExceeded):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, domain.ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, "request cancelled")
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	default:
		s.log.ErrorContext(ctx, "internal error", "err", err)
		return status.Error(codes.Internal, "internal error")
	}
}

func toNewTransaction(req *ledgerv1.CreateTransactionRequest) (domain.NewTransaction, error) {
	d, err := domain.ParseDate(req.GetDate())
	if err != nil {
		return domain.NewTransaction{}, &domain.ValidationError{Fields: map[string]string{"date": "must be a date in YYYY-MM-DD format"}}
	}
	return domain.NewTransaction{
		UserID:      req.GetUserId(),
		Amount:      domain.Money(req.GetAmountCents()),
		Category:    req.GetCategory(),
		Description: req.GetDescription(),
		Date:        d,
	}, nil
}

func toFilter(from, to, category string) (domain.TransactionFilter, error) {
	f := domain.TransactionFilter{Category: category}
	fields := map[string]string{}
	if from != "" {
		t, err := domain.ParseDate(from)
		if err != nil {
			fields["from"] = "must be a date in YYYY-MM-DD format"
		}
		f.From = &t
	}
	if to != "" {
		t, err := domain.ParseDate(to)
		if err != nil {
			fields["to"] = "must be a date in YYYY-MM-DD format"
		}
		f.To = &t
	}
	if len(fields) > 0 {
		return f, &domain.ValidationError{Fields: fields}
	}
	return f, nil
}

func toPBTransaction(t domain.Transaction) *ledgerv1.Transaction {
	return &ledgerv1.Transaction{
		Id:          t.ID,
		UserId:      t.UserID,
		AmountCents: int64(t.Amount),
		Category:    t.Category,
		Description: t.Description,
		Date:        t.Date.Format(domain.DateLayout),
		CreatedAt:   t.CreatedAt.UTC().Format(time.RFC3339),
	}
}

func toPBBudget(b domain.Budget) *ledgerv1.Budget {
	return &ledgerv1.Budget{
		UserId:     b.UserID,
		Category:   b.Category,
		LimitCents: int64(b.Limit),
		UpdatedAt:  b.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func toPBImportResult(r domain.ImportResult) *ledgerv1.ImportResult {
	out := &ledgerv1.ImportResult{
		Total: int32(r.Total), Created: int32(r.Created), Failed: int32(r.Failed),
		Errors: make([]*ledgerv1.RowError, 0, len(r.Errors)),
	}
	for _, e := range r.Errors {
		out.Errors = append(out.Errors, &ledgerv1.RowError{Row: int32(e.Row), Message: e.Message})
	}
	return out
}
