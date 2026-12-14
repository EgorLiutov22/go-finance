package usecase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"expense-tracker/internal/ledger/domain"
)

// ---- in-memory fakes ----

type memRepo struct {
	mu       sync.Mutex
	locks    sync.Map // "user:category" -> *sync.Mutex (emulates pg_advisory_xact_lock)
	txs      []domain.Transaction
	budgets  map[string]domain.Budget
	nextID   int64
	versions map[int64]int64
	slowDown time.Duration
	// afterSnapshot runs right after ReportSnapshot read the data (race tests).
	afterSnapshot func()
}

func newMemRepo() *memRepo {
	return &memRepo{budgets: map[string]domain.Budget{}, versions: map[int64]int64{}}
}

func bkey(u int64, c string) string { return fmt.Sprintf("%d:%s", u, c) }

func (m *memRepo) InCategoryTx(ctx context.Context, userID int64, category string, fn func(context.Context, TxRepository) error) error {
	l, _ := m.locks.LoadOrStore(bkey(userID, category), &sync.Mutex{})
	l.(*sync.Mutex).Lock()
	defer l.(*sync.Mutex).Unlock()
	return fn(ctx, m)
}

func (m *memRepo) GetBudget(_ context.Context, userID int64, category string) (*domain.Budget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.budgets[bkey(userID, category)]
	if !ok {
		return nil, nil
	}
	return &b, nil
}

func (m *memRepo) SpentInRange(_ context.Context, userID int64, category string, from, to time.Time) (domain.Money, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var s domain.Money
	for _, t := range m.txs {
		if t.UserID == userID && t.Category == category && !t.Date.Before(from) && t.Date.Before(to) {
			s += t.Amount
		}
	}
	return s, nil
}

func (m *memRepo) InsertTransaction(ctx context.Context, n domain.NewTransaction) (domain.Transaction, error) {
	if m.slowDown > 0 {
		select {
		case <-time.After(m.slowDown):
		case <-ctx.Done():
			return domain.Transaction{}, ctx.Err()
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	t := domain.Transaction{ID: m.nextID, UserID: n.UserID, Amount: n.Amount, Category: n.Category, Description: n.Description, Date: n.Date}
	m.txs = append(m.txs, t)
	m.versions[n.UserID]++ // same "transaction" as the insert
	return t, nil
}

func (m *memRepo) ListTransactions(_ context.Context, userID int64, f domain.TransactionFilter) ([]domain.Transaction, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Transaction
	for _, t := range m.txs {
		if t.UserID == userID && (f.Category == "" || f.Category == t.Category) {
			out = append(out, t)
		}
	}
	if f.Offset >= len(out) {
		return nil, nil
	}
	out = out[f.Offset:]
	if len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *memRepo) UpsertBudget(_ context.Context, b domain.Budget) (domain.Budget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.budgets[bkey(b.UserID, b.Category)] = b
	m.versions[b.UserID]++
	return b, nil
}

func (m *memRepo) ListBudgets(_ context.Context, userID int64) ([]domain.Budget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.Budget
	for _, b := range m.budgets {
		if b.UserID == userID {
			out = append(out, b)
		}
	}
	return out, nil
}

func (m *memRepo) ReportVersion(_ context.Context, userID int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.versions[userID], nil
}

// ReportSnapshot reads version and data under one lock: the in-memory
// equivalent of a REPEATABLE READ snapshot.
func (m *memRepo) ReportSnapshot(_ context.Context, userID int64, p domain.Period) (ReportSnapshot, error) {
	m.mu.Lock()
	snap := ReportSnapshot{Version: m.versions[userID]}
	agg := map[string]*domain.CategorySpending{}
	for _, t := range m.txs {
		if t.UserID != userID || t.Date.Before(p.From) || t.Date.After(p.To) {
			continue
		}
		if agg[t.Category] == nil {
			agg[t.Category] = &domain.CategorySpending{Category: t.Category}
		}
		agg[t.Category].Spent += t.Amount
		agg[t.Category].Count++
	}
	for _, v := range agg {
		snap.Spending = append(snap.Spending, *v)
	}
	for _, b := range m.budgets {
		if b.UserID == userID {
			snap.Budgets = append(snap.Budgets, b)
		}
	}
	m.mu.Unlock()
	if m.afterSnapshot != nil {
		m.afterSnapshot()
	}
	return snap, nil
}

type memCache struct {
	mu   sync.Mutex
	data map[string]domain.Summary
}

func (c *memCache) k(u, v int64, p domain.Period) string {
	return fmt.Sprintf("%d:v%d:%s:%s", u, v, p.From.Format(domain.DateLayout), p.To.Format(domain.DateLayout))
}
func (c *memCache) Get(_ context.Context, u, v int64, p domain.Period) (*domain.Summary, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.data[c.k(u, v, p)]; ok {
		return &s, nil
	}
	return nil, nil
}
func (c *memCache) Set(_ context.Context, u, v int64, p domain.Period, s domain.Summary) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data[c.k(u, v, p)] = s
	return nil
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func date(s string) time.Time { t, _ := time.Parse(domain.DateLayout, s); return t }

// ---- tests ----

func TestCreateTransactionBudgetRule(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name      string
		budget    domain.Money // 0 = no budget
		existing  []domain.Money
		amount    domain.Money
		txDate    string
		wantErr   error
		wantCount int
	}{
		{"no budget, any amount", 0, nil, 1_000_000, "2026-03-10", nil, 1},
		{"fits into budget", 10000, []domain.Money{5000}, 5000, "2026-03-10", nil, 2},
		{"exceeds budget -> rejected, not stored", 10000, []domain.Money{6000}, 4001, "2026-03-10", domain.ErrBudgetExceeded, 1},
		{"previous month spending does not count", 10000, []domain.Money{9000}, 9000, "2026-04-01", nil, 2},
		{"invalid amount", 10000, nil, 0, "2026-03-10", domain.ErrValidation, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := newMemRepo()
			svc := NewService(repo, nil, quietLog(), 2)
			if tt.budget > 0 {
				if _, err := svc.UpsertBudget(ctx, domain.Budget{UserID: 1, Category: "Food", Limit: tt.budget}); err != nil {
					t.Fatal(err)
				}
			}
			for _, a := range tt.existing {
				if _, err := svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: a, Category: "food", Date: date("2026-03-01")}); err != nil {
					t.Fatal(err)
				}
			}
			_, err := svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: tt.amount, Category: " FOOD ", Date: date(tt.txDate)})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if len(repo.txs) != tt.wantCount {
				t.Fatalf("stored %d transactions, want %d", len(repo.txs), tt.wantCount)
			}
		})
	}
}

func TestSummaryCacheHitMissAndVersioning(t *testing.T) {
	ctx := context.Background()
	repo := newMemRepo()
	cache := &memCache{data: map[string]domain.Summary{}}
	svc := NewService(repo, cache, quietLog(), 2)
	p := domain.Period{From: date("2026-03-01"), To: date("2026-03-31")}

	if _, err := svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: 1000, Category: "food", Date: date("2026-03-05")}); err != nil {
		t.Fatal(err)
	}

	steps := []struct {
		name       string
		before     func()
		wantCached bool
		wantTotal  domain.Money
	}{
		{"first call is a miss", nil, false, 1000},
		{"second call is a hit", nil, true, 1000},
		{"write bumps version -> miss", func() {
			_, _ = svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: 500, Category: "taxi", Date: date("2026-03-06")})
		}, false, 1500},
		{"hit again after recompute", nil, true, 1500},
	}
	for _, st := range steps {
		if st.before != nil {
			st.before()
		}
		s, cached, err := svc.Summary(ctx, 1, p)
		if err != nil {
			t.Fatal(err)
		}
		if cached != st.wantCached || s.Total != st.wantTotal {
			t.Fatalf("%s: cached=%v total=%d", st.name, cached, s.Total)
		}
	}
}

// Many concurrent inserts into one category must never overshoot the budget.
func TestBulkCreateRespectsBudgetUnderConcurrency(t *testing.T) {
	ctx := context.Background()
	repo := newMemRepo()
	svc := NewService(repo, nil, quietLog(), 8)
	_, _ = svc.UpsertBudget(ctx, domain.Budget{UserID: 1, Category: "food", Limit: 10000})

	items := make([]domain.NewTransaction, 25)
	for i := range items {
		items[i] = domain.NewTransaction{Amount: 1000, Category: "food", Date: date("2026-03-10")}
	}
	items[3].Amount = 0 // invalid row

	res, err := svc.BulkCreate(ctx, 1, items)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 25 || res.Created != 10 || res.Failed != 15 {
		t.Fatalf("result = %+v", res)
	}
	var sum domain.Money
	for _, tx := range repo.txs {
		sum += tx.Amount
	}
	if sum != 10000 {
		t.Fatalf("budget overshoot: stored %d", sum)
	}
	foundInvalid := false
	for _, e := range res.Errors {
		if e.Row == 4 {
			foundInvalid = true
		}
	}
	if !foundInvalid {
		t.Fatalf("row 4 (invalid amount) not reported: %+v", res.Errors)
	}
}

func TestBulkCreateCancellation(t *testing.T) {
	repo := newMemRepo()
	repo.slowDown = 20 * time.Millisecond
	svc := NewService(repo, nil, quietLog(), 2)

	items := make([]domain.NewTransaction, 50)
	for i := range items {
		items[i] = domain.NewTransaction{Amount: 100, Category: fmt.Sprintf("c%d", i), Date: date("2026-03-10")}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	var done atomic.Bool
	go func() {
		time.Sleep(2 * time.Second)
		if !done.Load() {
			panic("BulkCreate did not stop after cancellation")
		}
	}()
	res, err := svc.BulkCreate(ctx, 1, items)
	done.Store(true)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if res.Total != 50 || res.Created+res.Failed != 50 || res.Created >= 50 {
		t.Fatalf("result = %+v", res)
	}
	if res.Created != len(repo.txs) {
		t.Fatalf("created=%d stored=%d", res.Created, len(repo.txs))
	}
}

func TestImportCSV(t *testing.T) {
	ctx := context.Background()
	repo := newMemRepo()
	svc := NewService(repo, nil, quietLog(), 4)
	_, _ = svc.UpsertBudget(ctx, domain.Budget{UserID: 1, Category: "taxi", Limit: 50000}) // 500.00

	csv := "date;amount;category;description\n" +
		"2026-03-01;-100,00;food;a\n" + // line 2 ok
		"bad;100;food;b\n" + // line 3 bad date
		"2026-03-02;300;taxi;c\n" + // line 4 ok
		"2026-03-03;300;taxi;d\n" // line 5: 300+300 > 500, one of lines 4/5 is rejected
	res, err := svc.ImportCSV(ctx, 1, []byte(csv))
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 4 || res.Created != 2 || res.Failed != 2 {
		t.Fatalf("result = %+v", res)
	}
	// Rows are processed concurrently, so which of the two taxi rows wins is not fixed.
	if res.Errors[0].Row != 3 || (res.Errors[1].Row != 4 && res.Errors[1].Row != 5) {
		t.Fatalf("errors = %+v", res.Errors)
	}

	if _, err := svc.ImportCSV(ctx, 1, []byte("foo,bar\n1,2\n")); !errors.Is(err, domain.ErrValidation) {
		t.Fatalf("bad header err = %v", err)
	}
}

func TestExportCSV(t *testing.T) {
	ctx := context.Background()
	repo := newMemRepo()
	svc := NewService(repo, nil, quietLog(), 2)
	for i := 0; i < 3; i++ {
		_, _ = svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: 100, Category: "food", Date: date("2026-03-01")})
	}
	_, _ = svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 2, Amount: 100, Category: "food", Date: date("2026-03-01")})
	data, err := svc.ExportCSV(ctx, 1, domain.TransactionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(splitLines(string(data))); got != 4 { // header + 3 rows of user 1
		t.Fatalf("lines = %d:\n%s", got, data)
	}
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := range s {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return out
}

type memBudgetCache struct {
	mu   sync.Mutex
	data map[int64][]domain.Budget
	hits int
	dels int
}

func (c *memBudgetCache) Get(_ context.Context, u int64) ([]domain.Budget, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	b, ok := c.data[u]
	if ok {
		c.hits++
	}
	return b, ok, nil
}
func (c *memBudgetCache) Set(_ context.Context, u int64, b []domain.Budget) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.data[u] = b
	return nil
}
func (c *memBudgetCache) Invalidate(_ context.Context, u int64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.data, u)
	c.dels++
	return nil
}

// countingRepo counts reads that reach the database.
type countingRepo struct {
	*memRepo
	budgetReads int
}

func (r *countingRepo) ListBudgets(ctx context.Context, u int64) ([]domain.Budget, error) {
	r.budgetReads++
	return r.memRepo.ListBudgets(ctx, u)
}

func TestListBudgetsCacheAside(t *testing.T) {
	ctx := context.Background()
	repo := &countingRepo{memRepo: newMemRepo()}
	bc := &memBudgetCache{data: map[int64][]domain.Budget{}}
	svc := NewService(repo, nil, quietLog(), 2).WithBudgetCache(bc)

	steps := []struct {
		name      string
		action    func()
		wantLen   int
		wantReads int
	}{
		{"miss -> read DB and cache", nil, 0, 1},
		{"hit -> no DB read", nil, 0, 1},
		{"SetBudget deletes key", func() {
			if _, err := svc.UpsertBudget(ctx, domain.Budget{UserID: 1, Category: "food", Limit: 100}); err != nil {
				t.Fatal(err)
			}
		}, 1, 2},
		{"hit with new data", nil, 1, 2},
	}
	for _, st := range steps {
		if st.action != nil {
			st.action()
		}
		got, err := svc.ListBudgets(ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != st.wantLen || repo.budgetReads != st.wantReads {
			t.Fatalf("%s: len=%d reads=%d", st.name, len(got), repo.budgetReads)
		}
	}
	if bc.dels != 1 {
		t.Fatalf("DEL count = %d", bc.dels)
	}

	// The summary must NOT use the cached list: it reads budgets in the same
	// DB snapshot as the spending, so a stale list cannot leak into a report.
	bc.data[1] = []domain.Budget{{UserID: 1, Category: "food", Limit: 999999}}
	sum, _, err := svc.Summary(ctx, 1, domain.Period{From: date("2026-12-01"), To: date("2026-12-31")})
	if err != nil {
		t.Fatal(err)
	}
	if sum.TotalBudget != 100 {
		t.Fatalf("summary used the cached budget list: total budget = %d", sum.TotalBudget)
	}
}

// The question from the review: why Set uses the version from the snapshot and
// not the one read before the cache lookup. A write commits between the cache
// lookup (version 1) and the snapshot; the report must be stored under the
// version that matches its data.
func TestSummaryStoresUnderSnapshotVersion(t *testing.T) {
	ctx := context.Background()
	repo := newMemRepo()
	cache := &memCache{data: map[string]domain.Summary{}}
	svc := NewService(repo, cache, quietLog(), 2)
	p := domain.Period{From: date("2026-12-01"), To: date("2026-12-31")}
	add := func(amount domain.Money) {
		if _, err := svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: amount, Category: "food", Date: date("2026-12-05")}); err != nil {
			t.Fatal(err)
		}
	}
	add(100) // version 1

	// Case 1: write lands AFTER the snapshot was taken but before Set.
	// The snapshot (version 1, total 100) is stored under v1; the next call sees v2 → miss → 300.
	repo.afterSnapshot = func() { repo.afterSnapshot = nil; add(200) }
	s, _, _ := svc.Summary(ctx, 1, p)
	if s.Total != 100 {
		t.Fatalf("first summary = %d", s.Total)
	}
	if _, ok := cache.data[cache.k(1, 1, p)]; !ok {
		t.Fatalf("report must be stored under snapshot version 1, keys: %v", keys(cache))
	}
	s, cached, _ := svc.Summary(ctx, 1, p)
	if cached || s.Total != 300 {
		t.Fatalf("stale report served: cached=%v total=%d", cached, s.Total)
	}

	// Case 2: had we stored under a version read at Set time (old Redis INCR
	// design), key v3 would hold data of v2. Check every key matches its data.
	add(50) // v3
	_, _, _ = svc.Summary(ctx, 1, p)
	for v, want := range map[int64]domain.Money{1: 100, 2: 300, 3: 350} {
		if got, ok := cache.data[cache.k(1, v, p)]; ok && got.Total != want {
			t.Fatalf("key v%d holds total %d, want %d", v, got.Total, want)
		}
	}
}

func keys(c *memCache) []string {
	var out []string
	for k := range c.data {
		out = append(out, k)
	}
	return out
}

// Redis failures never fail a request: the report is computed from the DB.
type failingCache struct{}

func (failingCache) Get(context.Context, int64, int64, domain.Period) (*domain.Summary, error) {
	return nil, errors.New("redis: i/o timeout")
}
func (failingCache) Set(context.Context, int64, int64, domain.Period, domain.Summary) error {
	return errors.New("redis: i/o timeout")
}

type failingBudgetCache struct{}

func (failingBudgetCache) Get(context.Context, int64) ([]domain.Budget, bool, error) {
	return nil, false, errors.New("redis down")
}
func (failingBudgetCache) Set(context.Context, int64, []domain.Budget) error {
	return errors.New("redis down")
}
func (failingBudgetCache) Invalidate(context.Context, int64) error { return errors.New("redis down") }

func TestCacheFailuresDegradeToDatabase(t *testing.T) {
	ctx := context.Background()
	repo := newMemRepo()
	svc := NewService(repo, failingCache{}, quietLog(), 2).WithBudgetCache(failingBudgetCache{})
	if _, err := svc.UpsertBudget(ctx, domain.Budget{UserID: 1, Category: "food", Limit: 1000}); err != nil {
		t.Fatalf("budget write must succeed without Redis: %v", err)
	}
	if _, err := svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: 100, Category: "food", Date: date("2026-12-05")}); err != nil {
		t.Fatal(err)
	}
	s, cached, err := svc.Summary(ctx, 1, domain.Period{From: date("2026-12-01"), To: date("2026-12-31")})
	if err != nil || cached || s.Total != 100 {
		t.Fatalf("summary without Redis: %+v cached=%v err=%v", s.Total, cached, err)
	}
	bs, err := svc.ListBudgets(ctx, 1)
	if err != nil || len(bs) != 1 {
		t.Fatalf("budgets without Redis: %v %v", bs, err)
	}
}
