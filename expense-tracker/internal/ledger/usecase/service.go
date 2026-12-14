package usecase

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"sync"

	"expense-tracker/internal/ledger/domain"
)

// Service is the Ledger application service.
type Service struct {
	repo    Repository
	reports ReportCache
	budgets BudgetCache
	log     *slog.Logger
	workers int
}

// NewService wires the use cases. workers is the size of the bulk-import pool.
func NewService(repo Repository, reports ReportCache, log *slog.Logger, workers int) *Service {
	if reports == nil {
		reports = NoopCache{}
	}
	if log == nil {
		log = slog.Default()
	}
	if workers <= 0 {
		workers = 4
	}
	return &Service{repo: repo, reports: reports, budgets: NoopBudgetCache{}, log: log, workers: workers}
}

// WithBudgetCache enables caching of budget lists.
func (s *Service) WithBudgetCache(c BudgetCache) *Service {
	if c != nil {
		s.budgets = c
	}
	return s
}

// CreateTransaction validates the input, checks the monthly budget of the
// category and stores the transaction atomically.
func (s *Service) CreateTransaction(ctx context.Context, in domain.NewTransaction) (domain.Transaction, error) {
	// The report version is bumped inside the same DB transaction (see Repository),
	// so there is nothing to invalidate in Redis here.
	return s.create(ctx, in)
}

func (s *Service) create(ctx context.Context, in domain.NewTransaction) (domain.Transaction, error) {
	in = in.Normalize()
	if err := in.Validate(); err != nil {
		return domain.Transaction{}, err
	}
	var created domain.Transaction
	err := s.repo.InCategoryTx(ctx, in.UserID, in.Category, func(ctx context.Context, r TxRepository) error {
		budget, err := r.GetBudget(ctx, in.UserID, in.Category)
		if err != nil {
			return fmt.Errorf("get budget: %w", err)
		}
		if budget != nil {
			from, to := domain.MonthBounds(in.Date)
			spent, err := r.SpentInRange(ctx, in.UserID, in.Category, from, to)
			if err != nil {
				return fmt.Errorf("sum spent: %w", err)
			}
			if err := domain.CheckBudget(budget, spent, in.Amount); err != nil {
				return err
			}
		}
		created, err = r.InsertTransaction(ctx, in)
		return err
	})
	return created, err
}

// ListTransactions returns the user's transactions.
func (s *Service) ListTransactions(ctx context.Context, userID int64, f domain.TransactionFilter) ([]domain.Transaction, error) {
	f, err := f.Normalize()
	if err != nil {
		return nil, err
	}
	return s.repo.ListTransactions(ctx, userID, f)
}

// UpsertBudget creates or replaces the monthly limit for a category.
func (s *Service) UpsertBudget(ctx context.Context, b domain.Budget) (domain.Budget, error) {
	b = b.Normalize()
	if err := b.Validate(); err != nil {
		return domain.Budget{}, err
	}
	out, err := s.repo.UpsertBudget(ctx, b)
	if err != nil {
		return domain.Budget{}, err
	}
	// Reports are invalidated by the version bump in the same DB transaction.
	// The budget list cache is simply deleted: if DEL fails, the stale list lives
	// at most BUDGETS_CACHE_TTL, and reports never use the cached list.
	if err := s.budgets.Invalidate(ctx, b.UserID); err != nil {
		s.log.WarnContext(ctx, "budgets cache invalidate failed", "err", err, "user_id", b.UserID)
	}
	return out, nil
}

// ListBudgets returns all budgets of the user (cache-aside through Redis).
func (s *Service) ListBudgets(ctx context.Context, userID int64) ([]domain.Budget, error) {
	if cached, ok, err := s.budgets.Get(ctx, userID); err != nil {
		s.log.WarnContext(ctx, "budgets cache get failed", "err", err, "user_id", userID)
	} else if ok {
		s.log.DebugContext(ctx, "budgets cache HIT", "user_id", userID)
		return cached, nil
	}
	s.log.DebugContext(ctx, "budgets cache MISS", "user_id", userID)
	bs, err := s.repo.ListBudgets(ctx, userID)
	if err != nil {
		return nil, err
	}
	if err := s.budgets.Set(ctx, userID, bs); err != nil {
		s.log.WarnContext(ctx, "budgets cache set failed", "err", err, "user_id", userID)
	}
	return bs, nil
}

// Summary builds the spending report. The bool result is true on cache hit.
//
//  1. Read the current report version from PostgreSQL (primary-key lookup).
//  2. GET report:summary:<user>:v<version>:<from>:<to> — hit → return.
//  3. Miss → read version + spending + budgets in ONE repeatable-read snapshot,
//     build the report and SET it under the SNAPSHOT version, not the one from
//     step 1. A write may commit between steps 1 and 3; the snapshot version
//     always matches the data the report was built from, so a key never holds
//     data older than its version (see TestSummaryStoresUnderSnapshotVersion).
func (s *Service) Summary(ctx context.Context, userID int64, p domain.Period) (domain.Summary, bool, error) {
	from, to := p.From.Format(domain.DateLayout), p.To.Format(domain.DateLayout)
	version, err := s.repo.ReportVersion(ctx, userID)
	if err != nil {
		return domain.Summary{}, false, err
	}
	if cached, err := s.reports.Get(ctx, userID, version, p); err != nil {
		s.log.WarnContext(ctx, "report cache get failed", "err", err, "user_id", userID)
	} else if cached != nil {
		s.log.DebugContext(ctx, "report cache HIT", "user_id", userID, "version", version, "from", from, "to", to)
		return *cached, true, nil
	}
	s.log.DebugContext(ctx, "report cache MISS", "user_id", userID, "version", version, "from", from, "to", to)

	snap, err := s.repo.ReportSnapshot(ctx, userID, p)
	if err != nil {
		return domain.Summary{}, false, err
	}
	sum := domain.BuildSummary(p, snap.Spending, snap.Budgets)
	if err := s.reports.Set(ctx, userID, snap.Version, p, sum); err != nil {
		s.log.WarnContext(ctx, "report cache set failed", "err", err, "user_id", userID)
	}
	return sum, false, nil
}

// ExportCSV renders the user's transactions as CSV.
func (s *Service) ExportCSV(ctx context.Context, userID int64, f domain.TransactionFilter) ([]byte, error) {
	f.Limit = domain.MaxListLimit
	f.Offset = 0
	var all []domain.Transaction
	for {
		page, err := s.ListTransactions(ctx, userID, f)
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		if len(page) < f.Limit || len(all) >= 100_000 {
			break
		}
		f.Offset += len(page)
	}
	var buf bytes.Buffer
	if err := domain.WriteTransactionsCSV(&buf, all); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ImportCSV parses a bank export and stores valid rows through the worker pool.
// Every row goes through the same validation and budget check as a single create.
func (s *Service) ImportCSV(ctx context.Context, userID int64, data []byte) (domain.ImportResult, error) {
	rows, parseErrs, err := domain.ParseTransactionsCSV(bytes.NewReader(data), userID)
	if err != nil {
		if errors.Is(err, domain.ErrEmptyCSV) {
			return domain.ImportResult{}, &domain.ValidationError{Fields: map[string]string{"file": "csv is empty"}}
		}
		return domain.ImportResult{}, err
	}
	items := make([]domain.NewTransaction, len(rows))
	labels := make([]int, len(rows))
	for i, r := range rows {
		items[i] = r.Tx
		labels[i] = r.Line
	}
	res, err := s.createMany(ctx, userID, items, labels)
	res.Total += len(parseErrs)
	res.Failed += len(parseErrs)
	res.Errors = append(parseErrs, res.Errors...)
	sortRowErrors(res.Errors)
	return res, err
}

// BulkCreate stores many transactions concurrently. Row numbers in the result
// are 1-based positions in the input slice.
func (s *Service) BulkCreate(ctx context.Context, userID int64, items []domain.NewTransaction) (domain.ImportResult, error) {
	if len(items) == 0 {
		return domain.ImportResult{}, &domain.ValidationError{Fields: map[string]string{"items": "must not be empty"}}
	}
	if len(items) > domain.MaxImportRows {
		return domain.ImportResult{}, &domain.ValidationError{Fields: map[string]string{"items": "too many items"}}
	}
	labels := make([]int, len(items))
	for i := range items {
		items[i].UserID = userID
		labels[i] = i + 1
	}
	return s.createMany(ctx, userID, items, labels)
}

// createMany is a bounded worker pool. Each worker writes only to its own
// index of results, so no mutex is needed; context cancellation stops the
// producer and the workers, and not-started rows are reported as cancelled.
func (s *Service) createMany(ctx context.Context, userID int64, items []domain.NewTransaction, labels []int) (domain.ImportResult, error) {
	type outcome struct {
		done bool
		err  error
	}
	results := make([]outcome, len(items))
	jobs := make(chan int)

	var wg sync.WaitGroup
	workers := min(s.workers, max(len(items), 1))
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				if ctx.Err() != nil {
					continue // drain without work; row stays "not done"
				}
				_, err := s.create(ctx, items[i])
				results[i] = outcome{done: true, err: err}
			}
		}()
	}

produce:
	for i := range items {
		select {
		case <-ctx.Done():
			break produce
		case jobs <- i:
		}
	}
	close(jobs)
	wg.Wait()

	res := domain.ImportResult{Total: len(items)}
	for i, r := range results {
		switch {
		case !r.done:
			res.Failed++
			res.Errors = append(res.Errors, domain.RowError{Row: labels[i], Message: "cancelled"})
		case r.err != nil:
			res.Failed++
			res.Errors = append(res.Errors, domain.RowError{Row: labels[i], Message: rowMessage(r.err)})
		default:
			res.Created++
		}
	}
	return res, ctx.Err()
}

func rowMessage(err error) string {
	var ve *domain.ValidationError
	var be *domain.BudgetExceededError
	switch {
	case errors.As(err, &ve), errors.As(err, &be):
		return err.Error()
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "cancelled"
	default:
		return "internal error"
	}
}

func sortRowErrors(errs []domain.RowError) {
	sort.SliceStable(errs, func(i, j int) bool { return errs[i].Row < errs[j].Row })
}
