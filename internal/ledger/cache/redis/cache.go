package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"expense-tracker/internal/ledger/domain"
	"expense-tracker/internal/ledger/usecase"
	"expense-tracker/pkg/breaker"
)

// Cache implements usecase.ReportCache; Cache.BudgetCache() implements usecase.BudgetCache.
type Cache struct {
	rdb        *goredis.Client
	reportTTL  time.Duration
	budgetsTTL time.Duration
	opTimeout  time.Duration
	br         *breaker.Breaker
	m          *Metrics
	log        *slog.Logger
}

var (
	_ usecase.ReportCache = (*Cache)(nil)
	_ usecase.BudgetCache = budgetCache{}
)

// New wires the cache. All Redis calls go through one breaker.
func New(rdb *goredis.Client, cfg Config, m *Metrics, log *slog.Logger) *Cache {
	c := &Cache{
		rdb: rdb, reportTTL: cfg.ReportTTL, budgetsTTL: cfg.BudgetsTTL, opTimeout: cfg.OpTimeout,
		m: m, log: log,
	}
	c.br = breaker.New(cfg.BreakerFailures, cfg.BreakerCooldown).OnStateChange(func(from, to breaker.State) {
		m.breaker.Set(float64(to))
		if to == breaker.Closed {
			log.Info("redis breaker closed, cache enabled again", "from", from.String())
		} else {
			log.Warn("redis breaker state changed", "from", from.String(), "to", to.String())
		}
	})
	return c
}

// Breaker exposes the breaker (tests, diagnostics).
func (c *Cache) Breaker() *breaker.Breaker { return c.br }

// errBypass is returned by run when the breaker skips Redis.
var errBypass = errors.New("redis bypassed: circuit breaker is open")

// run sends one Redis call through the breaker with its own short timeout.
// goredis.Nil (key not found) is a successful call.
func (c *Cache) run(ctx context.Context, op string, f func(ctx context.Context) error) error {
	if !c.br.Allow() {
		return errBypass
	}
	opCtx, cancel := context.WithTimeout(ctx, c.opTimeout)
	defer cancel()
	start := time.Now()
	err := f(opCtx)
	c.m.duration.WithLabelValues(op).Observe(time.Since(start).Seconds())
	switch {
	case err == nil || errors.Is(err, goredis.Nil):
		c.br.Success()
	case ctx.Err() != nil:
		c.br.Ignore() // the client went away; says nothing about Redis
	default:
		c.br.Failure()
	}
	return err
}

// ---------- keys ----------

func ReportKey(userID, version int64, from, to time.Time) string {
	return fmt.Sprintf("report:summary:%d:v%d:%s:%s", userID, version,
		from.Format(domain.DateLayout), to.Format(domain.DateLayout))
}

func BudgetsKey(userID int64) string { return fmt.Sprintf("budgets:all:%d", userID) }

// ---------- generic get/set with metrics ----------

// get returns (data, true) on hit. Errors are returned for logging; bypass is
// not an error. Callers treat anything but a hit as a miss.
func (c *Cache) get(ctx context.Context, cache, key string) ([]byte, bool, error) {
	var data []byte
	err := c.run(ctx, opGet, func(ctx context.Context) error {
		var e error
		data, e = c.rdb.Get(ctx, key).Bytes()
		return e
	})
	switch {
	case err == nil:
		return data, true, nil
	case errors.Is(err, goredis.Nil):
		c.m.inc(cache, opGet, resMiss)
		return nil, false, nil
	case errors.Is(err, errBypass):
		c.m.inc(cache, opGet, resBypass)
		return nil, false, nil
	default:
		c.m.inc(cache, opGet, resError)
		return nil, false, fmt.Errorf("redis GET %s: %w", key, err)
	}
}

func (c *Cache) set(ctx context.Context, cache, key string, value any, ttl time.Duration) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	err = c.run(ctx, opSet, func(ctx context.Context) error { return c.rdb.Set(ctx, key, data, ttl).Err() })
	switch {
	case err == nil:
		c.m.inc(cache, opSet, resOK)
		return nil
	case errors.Is(err, errBypass):
		c.m.inc(cache, opSet, resBypass)
		return nil
	default:
		c.m.inc(cache, opSet, resError)
		return fmt.Errorf("redis SET %s: %w", key, err)
	}
}

// ---------- report summary ----------

// Get returns nil, nil on miss. A broken value counts as "corrupt" and is a
// miss: it never disables Redis and is overwritten by the next Set.
func (c *Cache) Get(ctx context.Context, userID, version int64, p domain.Period) (*domain.Summary, error) {
	data, ok, err := c.get(ctx, cacheReport, ReportKey(userID, version, p.From, p.To))
	if !ok {
		return nil, err
	}
	var v summaryJSON
	if err := json.Unmarshal(data, &v); err != nil {
		c.m.inc(cacheReport, opGet, resCorrupt)
		return nil, nil
	}
	s, err := v.toDomain()
	if err != nil {
		c.m.inc(cacheReport, opGet, resCorrupt)
		return nil, nil
	}
	c.m.inc(cacheReport, opGet, resHit)
	return &s, nil
}

// Set stores the report under the version of the snapshot it was built from.
func (c *Cache) Set(ctx context.Context, userID, version int64, p domain.Period, s domain.Summary) error {
	return c.set(ctx, cacheReport, ReportKey(userID, version, p.From, p.To), summaryFromDomain(s), c.reportTTL)
}

// ---------- budgets ----------

// BudgetCache returns the budget-list view of the same cache.
func (c *Cache) BudgetCache() usecase.BudgetCache { return budgetCache{c} }

type budgetCache struct{ c *Cache }

func (b budgetCache) Get(ctx context.Context, userID int64) ([]domain.Budget, bool, error) {
	data, ok, err := b.c.get(ctx, cacheBudgets, BudgetsKey(userID))
	if !ok {
		return nil, false, err
	}
	var v []budgetJSON
	if err := json.Unmarshal(data, &v); err != nil {
		b.c.m.inc(cacheBudgets, opGet, resCorrupt)
		return nil, false, nil
	}
	out := make([]domain.Budget, 0, len(v))
	for _, x := range v {
		out = append(out, domain.Budget{UserID: userID, Category: x.Category, Limit: domain.Money(x.LimitCents), UpdatedAt: x.UpdatedAt})
	}
	b.c.m.inc(cacheBudgets, opGet, resHit)
	return out, true, nil
}

func (b budgetCache) Set(ctx context.Context, userID int64, budgets []domain.Budget) error {
	v := make([]budgetJSON, 0, len(budgets))
	for _, x := range budgets {
		v = append(v, budgetJSON{Category: x.Category, LimitCents: int64(x.Limit), UpdatedAt: x.UpdatedAt})
	}
	return b.c.set(ctx, cacheBudgets, BudgetsKey(userID), v, b.c.budgetsTTL)
}

// Invalidate runs DEL budgets:all:<user> after a successful SetBudget.
// When it fails or is bypassed the stale list lives at most BUDGETS_CACHE_TTL.
func (b budgetCache) Invalidate(ctx context.Context, userID int64) error {
	key := BudgetsKey(userID)
	err := b.c.run(ctx, opInvalidate, func(ctx context.Context) error { return b.c.rdb.Del(ctx, key).Err() })
	switch {
	case err == nil:
		b.c.m.inc(cacheBudgets, opInvalidate, resOK)
		return nil
	case errors.Is(err, errBypass):
		b.c.m.inc(cacheBudgets, opInvalidate, resBypass)
		return fmt.Errorf("redis DEL %s skipped, stale list lives until TTL: %w", key, err)
	default:
		b.c.m.inc(cacheBudgets, opInvalidate, resError)
		return fmt.Errorf("redis DEL %s: %w", key, err)
	}
}

// ---------- JSON values (stored as strings, readable in redis-cli) ----------

type categoryJSON struct {
	Category          string  `json:"category"`
	SpentCents        int64   `json:"spent_cents"`
	Count             int     `json:"count"`
	BudgetCents       int64   `json:"budget_cents"`
	HasBudget         bool    `json:"has_budget"`
	BudgetUsedPercent float64 `json:"budget_used_percent"`
	Exceeded          bool    `json:"exceeded"`
}

type summaryJSON struct {
	From              string         `json:"from"`
	To                string         `json:"to"`
	TotalCents        int64          `json:"total_cents"`
	TransactionsCount int            `json:"transactions_count"`
	TotalBudgetCents  int64          `json:"total_budget_cents"`
	BudgetUsedPercent float64        `json:"budget_used_percent"`
	Categories        []categoryJSON `json:"categories"`
}

type budgetJSON struct {
	Category   string    `json:"category"`
	LimitCents int64     `json:"limit_cents"`
	UpdatedAt  time.Time `json:"updated_at"`
}

func summaryFromDomain(s domain.Summary) summaryJSON {
	v := summaryJSON{
		From: s.From.Format(domain.DateLayout), To: s.To.Format(domain.DateLayout),
		TotalCents: int64(s.Total), TransactionsCount: s.TransactionsCount,
		TotalBudgetCents: int64(s.TotalBudget), BudgetUsedPercent: s.BudgetUsedPercent,
		Categories: make([]categoryJSON, 0, len(s.Categories)),
	}
	for _, c := range s.Categories {
		v.Categories = append(v.Categories, categoryJSON{
			Category: c.Category, SpentCents: int64(c.Spent), Count: c.Count,
			BudgetCents: int64(c.Budget), HasBudget: c.HasBudget,
			BudgetUsedPercent: c.BudgetUsedPercent, Exceeded: c.Exceeded,
		})
	}
	return v
}

func (v summaryJSON) toDomain() (domain.Summary, error) {
	from, err := domain.ParseDate(v.From)
	if err != nil {
		return domain.Summary{}, err
	}
	to, err := domain.ParseDate(v.To)
	if err != nil {
		return domain.Summary{}, err
	}
	s := domain.Summary{
		From: from, To: to, Total: domain.Money(v.TotalCents), TransactionsCount: v.TransactionsCount,
		TotalBudget: domain.Money(v.TotalBudgetCents), BudgetUsedPercent: v.BudgetUsedPercent,
		Categories: make([]domain.CategoryReport, 0, len(v.Categories)),
	}
	for _, c := range v.Categories {
		s.Categories = append(s.Categories, domain.CategoryReport{
			Category: c.Category, Spent: domain.Money(c.SpentCents), Count: c.Count,
			Budget: domain.Money(c.BudgetCents), HasBudget: c.HasBudget,
			BudgetUsedPercent: c.BudgetUsedPercent, Exceeded: c.Exceeded,
		})
	}
	return s, nil
}
