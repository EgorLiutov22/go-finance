//go:build integration

package redis

import (
	"context"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	goredis "github.com/redis/go-redis/v9"
	tcredis "github.com/testcontainers/testcontainers-go/modules/redis"

	"expense-tracker/pkg/breaker"
)

// Run: go test -tags integration ./internal/ledger/... (needs Docker).

func startRedis(t *testing.T) (*tcredis.RedisContainer, string) {
	t.Helper()
	ctx := context.Background()
	ctr, err := tcredis.Run(ctx, "redis:7-alpine")
	if err != nil {
		t.Fatalf("start redis container: %v", err)
	}
	t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })
	uri, err := ctr.ConnectionString(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opt, err := goredis.ParseURL(uri)
	if err != nil {
		t.Fatal(err)
	}
	return ctr, opt.Addr
}

func realCache(t *testing.T, addr string, cfg Config) (*Cache, *goredis.Client, *Metrics) {
	t.Helper()
	cfg.Addr = addr
	rdb := NewClient(cfg)
	t.Cleanup(func() { _ = rdb.Close() })
	if err := Ping(context.Background(), rdb, cfg, quiet()); err != nil {
		t.Fatal(err)
	}
	m := NewMetrics(prometheus.NewRegistry())
	return New(rdb, cfg, m, quiet()), rdb, m
}

func TestRealRedisHitMissTTLInvalidation(t *testing.T) {
	ctx := context.Background()
	_, addr := startRedis(t)
	cfg := testConfig(addr)
	cfg.ReportTTL = time.Second
	c, rdb, m := realCache(t, addr, cfg)

	if s, err := c.Get(ctx, 1, 1, dec); s != nil || err != nil {
		t.Fatalf("expected miss: %v %v", s, err)
	}
	if err := c.Set(ctx, 1, 1, dec, sample()); err != nil {
		t.Fatal(err)
	}
	if s, _ := c.Get(ctx, 1, 1, dec); s == nil || s.Total != 150050 {
		t.Fatalf("expected hit, got %+v", s)
	}
	if ttl := rdb.TTL(ctx, ReportKey(1, 1, dec.From, dec.To)).Val(); ttl <= 0 || ttl > time.Second {
		t.Fatalf("ttl = %v", ttl)
	}
	time.Sleep(1200 * time.Millisecond)
	if s, _ := c.Get(ctx, 1, 1, dec); s != nil {
		t.Fatal("expected miss after TTL")
	}

	bc := c.BudgetCache()
	_ = bc.Set(ctx, 1, nil)
	if _, ok, _ := bc.Get(ctx, 1); !ok {
		t.Fatal("budgets hit expected")
	}
	if err := bc.Invalidate(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if n := rdb.Exists(ctx, BudgetsKey(1)).Val(); n != 0 {
		t.Fatal("budgets key must be deleted")
	}
	if count(m, "report", "get", "hit") != 1 || count(m, "report", "get", "miss") != 2 {
		t.Fatal("metrics")
	}
}

// TestRedisOutage: hung Redis (CLIENT PAUSE) and stopped Redis must cost at
// most a few short timeouts, then the breaker bypasses Redis; after recovery
// one probe closes the breaker.
func TestRedisOutage(t *testing.T) {
	ctx := context.Background()
	ctr, addr := startRedis(t)
	cfg := testConfig(addr) // OpTimeout 100ms, 3 failures, cooldown 100ms
	cfg.BreakerCooldown = 500 * time.Millisecond
	c, _, m := realCache(t, addr, cfg)
	_ = c.Set(ctx, 1, 1, dec, sample())

	// --- hung Redis ---
	admin := goredis.NewClient(&goredis.Options{Addr: addr})
	defer admin.Close()
	if err := admin.Do(ctx, "CLIENT", "PAUSE", "2000", "ALL").Err(); err != nil {
		t.Fatalf("CLIENT PAUSE: %v", err)
	}
	start := time.Now()
	for i := 0; i < 10; i++ {
		if s, _ := c.Get(ctx, 1, 1, dec); s != nil {
			t.Fatal("paused Redis cannot answer")
		}
	}
	elapsed := time.Since(start)
	// 3 timeouts of ~100ms, then 7 instant bypasses. Default go-redis
	// settings (3s read timeout + 3 retries) would take tens of seconds.
	if elapsed > time.Second {
		t.Fatalf("10 calls against a paused Redis took %v", elapsed)
	}
	if c.Breaker().State() != breaker.Open {
		t.Fatalf("breaker = %v", c.Breaker().State())
	}
	if count(m, "report", "get", "error") != 3 || count(m, "report", "get", "bypass") != 7 {
		t.Fatalf("error=%d bypass=%d", count(m, "report", "get", "error"), count(m, "report", "get", "bypass"))
	}

	// --- recovery: pause ends, after cooldown one probe closes the breaker ---
	time.Sleep(2 * time.Second)
	if s, _ := c.Get(ctx, 1, 1, dec); s == nil {
		t.Fatal("expected hit after recovery")
	}
	if c.Breaker().State() != breaker.Closed {
		t.Fatalf("breaker = %v after recovery", c.Breaker().State())
	}

	// --- stopped Redis ---
	stopTimeout := time.Second
	if err := ctr.Stop(ctx, &stopTimeout); err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	for i := 0; i < 10; i++ {
		_, _ = c.Get(ctx, 1, 1, dec)
		_ = c.Set(ctx, 1, 1, dec, sample())
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("20 calls against a stopped Redis took %v", d)
	}
	if c.Breaker().State() != breaker.Open {
		t.Fatalf("breaker = %v with Redis stopped", c.Breaker().State())
	}
}
