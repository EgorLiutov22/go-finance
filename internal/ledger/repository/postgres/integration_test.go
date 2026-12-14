//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	goredis "github.com/redis/go-redis/v9"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	rediscache "expense-tracker/internal/ledger/cache/redis"
	"expense-tracker/internal/ledger/domain"
	"expense-tracker/internal/ledger/migrations"
	"expense-tracker/internal/ledger/repository/postgres"
	"expense-tracker/internal/ledger/usecase"
	"expense-tracker/pkg/migrate"
)

// Run: go test -tags integration ./internal/ledger/... (needs Docker).

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func startPostgres(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	ctr, err := tcpostgres.Run(ctx, "postgres:16-alpine",
		tcpostgres.WithDatabase("ledger"),
		tcpostgres.WithUsername("test"),
		tcpostgres.WithPassword("test"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })
	dsn, err := ctr.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate.Up(dsn, migrations.FS, "goose_ledger_version"); err != nil {
		t.Fatal(err)
	}
	return dsn
}

// newInstance simulates one Ledger process: its own pool and service.
func newInstance(t *testing.T, dsn string) (*usecase.Service, *postgres.Repository) {
	t.Helper()
	pool, err := pgxpool.New(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	repo := postgres.New(pool)
	return usecase.NewService(repo, nil, quiet(), 8), repo
}

func day(s string) time.Time { t, _ := domain.ParseDate(s); return t }

// Two Ledger instances write into one category concurrently. The budget check
// is protected by a PostgreSQL advisory lock inside the transaction, so
// together they never exceed the limit (an in-process mutex would not help).
func TestConcurrentSpendingAcrossTwoInstances(t *testing.T) {
	ctx := context.Background()
	dsn := startPostgres(t)
	a, repo := newInstance(t, dsn)
	b, _ := newInstance(t, dsn)

	if _, err := a.UpsertBudget(ctx, domain.Budget{UserID: 1, Category: "food", Limit: 10000}); err != nil {
		t.Fatal(err)
	}

	const n = 40
	var wg sync.WaitGroup
	var mu sync.Mutex
	created, exceeded := 0, 0
	for i := 0; i < n; i++ {
		svc := a
		if i%2 == 1 {
			svc = b
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: 1000, Category: "food", Date: day("2026-12-10")})
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				created++
			case errors.Is(err, domain.ErrBudgetExceeded):
				exceeded++
			default:
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()

	if created != 10 || exceeded != n-10 {
		t.Fatalf("created=%d exceeded=%d", created, exceeded)
	}
	snap, err := repo.ReportSnapshot(ctx, 1, domain.Period{From: day("2026-12-01"), To: day("2026-12-31")})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Spending) != 1 || snap.Spending[0].Spent != 10000 {
		t.Fatalf("stored spending = %+v", snap.Spending)
	}
	// 1 budget upsert + 10 inserts, each bumped the version in its own transaction;
	// rejected transactions rolled back and did not bump it.
	if snap.Version != 11 {
		t.Fatalf("report version = %d, want 11", snap.Version)
	}
}

// Full path with real PostgreSQL and real Redis: miss → hit → write in the
// other instance → miss with fresh data; Redis stopped → served from DB.
func TestSummaryCacheEndToEnd(t *testing.T) {
	ctx := context.Background()
	dsn := startPostgres(t)

	rc, err := tcredis.Run(ctx, "redis:7-alpine")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rc.Terminate(context.Background()) })
	uri, _ := rc.ConnectionString(ctx)
	opt, _ := goredis.ParseURL(uri)

	cfg := rediscache.Config{
		Addr: opt.Addr, ReportTTL: 30 * time.Second, BudgetsTTL: 20 * time.Second,
		DialTimeout: 300 * time.Millisecond, OpTimeout: 150 * time.Millisecond,
		BreakerFailures: 3, BreakerCooldown: time.Second,
	}
	rdb := rediscache.NewClient(cfg)
	t.Cleanup(func() { _ = rdb.Close() })
	cache := rediscache.New(rdb, cfg, rediscache.NewMetrics(prometheus.NewRegistry()), quiet())

	pool, _ := pgxpool.New(ctx, dsn)
	t.Cleanup(pool.Close)
	cached := usecase.NewService(postgres.New(pool), cache, quiet(), 4).WithBudgetCache(cache.BudgetCache())
	other, _ := newInstance(t, dsn) // second instance, writes only

	p := domain.Period{From: day("2026-12-01"), To: day("2026-12-31")}
	add := func(svc *usecase.Service, amount domain.Money) {
		if _, err := svc.CreateTransaction(ctx, domain.NewTransaction{UserID: 1, Amount: amount, Category: "food", Date: day("2026-12-05")}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name string, wantCached bool, wantTotal domain.Money) {
		t.Helper()
		s, hit, err := cached.Summary(ctx, 1, p)
		if err != nil || hit != wantCached || s.Total != wantTotal {
			t.Fatalf("%s: hit=%v total=%d err=%v", name, hit, s.Total, err)
		}
	}

	add(cached, 100)
	check("first call: miss", false, 100)
	check("second call: hit", true, 100)
	add(other, 50) // the write happens in ANOTHER instance: no Redis call at all
	check("version bumped in DB: miss with fresh data", false, 150)
	check("hit again", true, 150)

	stop := time.Second
	if err := rc.Stop(ctx, &stop); err != nil {
		t.Fatal(err)
	}
	add(other, 25)
	check("Redis stopped: served from DB", false, 175)
	check("still served from DB", false, 175)
}
