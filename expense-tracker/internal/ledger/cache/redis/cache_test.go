package redis

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"expense-tracker/internal/ledger/domain"
	"expense-tracker/pkg/breaker"
)

// Fast unit tests on miniredis (in-process server, real RESP protocol).
// Real Redis, CLIENT PAUSE and container stop are in integration_test.go.

func testConfig(addr string) Config {
	return Config{
		Addr: addr, ReportTTL: 30 * time.Second, BudgetsTTL: 20 * time.Second,
		DialTimeout: 200 * time.Millisecond, OpTimeout: 100 * time.Millisecond,
		BreakerFailures: 3, BreakerCooldown: 100 * time.Millisecond,
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newTestCache(t *testing.T) (*Cache, *miniredis.Miniredis, *Metrics) {
	t.Helper()
	mr := miniredis.RunT(t)
	cfg := testConfig(mr.Addr())
	rdb := NewClient(cfg)
	t.Cleanup(func() { _ = rdb.Close() })
	m := NewMetrics(prometheus.NewRegistry())
	return New(rdb, cfg, m, quiet()), mr, m
}

func count(m *Metrics, cache, op, result string) int {
	return int(testutil.ToFloat64(m.ops.WithLabelValues(cache, op, result)))
}

func day(s string) time.Time { t, _ := domain.ParseDate(s); return t }

var dec = domain.Period{From: day("2026-12-01"), To: day("2026-12-31")}

func sample() domain.Summary {
	return domain.Summary{From: dec.From, To: dec.To, Total: 150050, TransactionsCount: 2,
		Categories: []domain.CategoryReport{{Category: "продукты", Spent: 150050, Count: 2, Budget: 300000, HasBudget: true, BudgetUsedPercent: 50.02}}}
}

func TestReportHitMissTTLAndVersions(t *testing.T) {
	ctx := context.Background()
	c, mr, m := newTestCache(t)

	steps := []struct {
		name    string
		action  func()
		user    int64
		version int64
		wantHit bool
	}{
		{"empty -> miss", nil, 1, 1, false},
		{"set v1 -> hit", func() { _ = c.Set(ctx, 1, 1, dec, sample()) }, 1, 1, true},
		{"other user -> miss", nil, 2, 1, false},
		{"new version -> miss", nil, 1, 2, false},
		{"old version still readable until TTL", nil, 1, 1, true},
		{"after TTL -> miss", func() { mr.FastForward(31 * time.Second) }, 1, 1, false},
	}
	for _, st := range steps {
		if st.action != nil {
			st.action()
		}
		got, err := c.Get(ctx, st.user, st.version, dec)
		if err != nil {
			t.Fatalf("%s: %v", st.name, err)
		}
		if (got != nil) != st.wantHit {
			t.Fatalf("%s: hit=%v", st.name, got != nil)
		}
		if got != nil && (got.Total != 150050 || got.Categories[0].Category != "продукты" || !got.From.Equal(dec.From)) {
			t.Fatalf("%s: round trip %+v", st.name, got)
		}
	}
	if count(m, "report", "get", "hit") != 2 || count(m, "report", "get", "miss") != 4 || count(m, "report", "set", "ok") != 1 {
		t.Fatalf("metrics hit=%d miss=%d set=%d", count(m, "report", "get", "hit"), count(m, "report", "get", "miss"), count(m, "report", "set", "ok"))
	}
}

func TestKeyFormatAndTTL(t *testing.T) {
	ctx := context.Background()
	c, mr, _ := newTestCache(t)
	_ = c.Set(ctx, 7, 3, dec, sample())
	key := "report:summary:7:v3:2026-12-01:2026-12-31"
	if !mr.Exists(key) || mr.TTL(key) != 30*time.Second {
		t.Fatalf("key/ttl: %v %v", mr.Keys(), mr.TTL(key))
	}
	raw, _ := mr.Get(key)
	var v map[string]any
	if json.Unmarshal([]byte(raw), &v) != nil || v["from"] != "2026-12-01" {
		t.Fatalf("value is not readable JSON: %s", raw)
	}
	_ = c.BudgetCache().Set(ctx, 7, nil)
	if mr.TTL("budgets:all:7") != 20*time.Second {
		t.Fatalf("budgets ttl = %v", mr.TTL("budgets:all:7"))
	}
}

func TestBudgetsCache(t *testing.T) {
	ctx := context.Background()
	c, mr, m := newTestCache(t)
	bc := c.BudgetCache()
	budgets := []domain.Budget{{UserID: 1, Category: "продукты", Limit: 300000}, {UserID: 1, Category: "такси", Limit: 50000}}

	tests := []struct {
		name    string
		action  func()
		wantHit bool
		wantLen int
	}{
		{"miss on empty", nil, false, 0},
		{"hit after set", func() { _ = bc.Set(ctx, 1, budgets) }, true, 2},
		{"DEL after SetBudget -> miss", func() { _ = bc.Invalidate(ctx, 1) }, false, 0},
		{"empty list is cached as hit", func() { _ = bc.Set(ctx, 1, nil) }, true, 0},
		{"expires after TTL", func() { mr.FastForward(21 * time.Second) }, false, 0},
	}
	for _, tt := range tests {
		if tt.action != nil {
			tt.action()
		}
		got, ok, err := bc.Get(ctx, 1)
		if err != nil || ok != tt.wantHit || len(got) != tt.wantLen {
			t.Fatalf("%s: ok=%v len=%d err=%v", tt.name, ok, len(got), err)
		}
	}
	if count(m, "budgets", "invalidate", "ok") != 1 {
		t.Fatal("invalidate metric")
	}
}

func TestCorruptValueIsMissAndKeepsRedisEnabled(t *testing.T) {
	ctx := context.Background()
	c, mr, m := newTestCache(t)
	for i := 0; i < 5; i++ { // more than BreakerFailures
		_ = mr.Set("report:summary:1:v1:2026-12-01:2026-12-31", "{not json")
		if s, err := c.Get(ctx, 1, 1, dec); s != nil || err != nil {
			t.Fatalf("corrupt report: %v %v", s, err)
		}
	}
	_ = mr.Set("budgets:all:1", "garbage")
	if _, ok, err := c.BudgetCache().Get(ctx, 1); ok || err != nil {
		t.Fatalf("corrupt budgets: %v %v", ok, err)
	}
	if c.Breaker().State() != breaker.Closed {
		t.Fatal("a broken value must not open the breaker")
	}
	if count(m, "report", "get", "corrupt") != 5 || count(m, "budgets", "get", "corrupt") != 1 {
		t.Fatal("corrupt metrics")
	}
	// The next Set overwrites the broken value.
	_ = c.Set(ctx, 1, 1, dec, sample())
	if s, _ := c.Get(ctx, 1, 1, dec); s == nil {
		t.Fatal("value not repaired by Set")
	}
}

func TestErrorsOpenBreakerThenProbeRecovers(t *testing.T) {
	ctx := context.Background()
	c, mr, m := newTestCache(t)

	mr.SetError("LOADING Redis is loading the dataset in memory")
	for i := 0; i < 3; i++ {
		if s, err := c.Get(ctx, 1, 1, dec); s != nil || err == nil {
			t.Fatalf("call %d: expected error, got %v %v", i, s, err)
		}
	}
	if c.Breaker().State() != breaker.Open {
		t.Fatalf("breaker = %v after 3 errors", c.Breaker().State())
	}
	// Open: Redis is not called at all.
	if s, err := c.Get(ctx, 1, 1, dec); s != nil || err != nil {
		t.Fatalf("bypass must be a silent miss: %v %v", s, err)
	}
	if err := c.Set(ctx, 1, 1, dec, sample()); err != nil {
		t.Fatalf("bypassed set must not fail: %v", err)
	}
	if count(m, "report", "get", "error") != 3 || count(m, "report", "get", "bypass") != 1 || count(m, "report", "set", "bypass") != 1 {
		t.Fatal("error/bypass metrics")
	}
	if err := c.BudgetCache().Invalidate(ctx, 1); err == nil || count(m, "budgets", "invalidate", "bypass") != 1 {
		t.Fatal("bypassed DEL must be reported (stale list until TTL)")
	}

	// Redis is back; after the cooldown one probe closes the breaker.
	mr.SetError("")
	time.Sleep(150 * time.Millisecond)
	if err := c.Set(ctx, 1, 1, dec, sample()); err != nil {
		t.Fatal(err)
	}
	if c.Breaker().State() != breaker.Closed {
		t.Fatalf("breaker = %v after successful probe", c.Breaker().State())
	}
	if s, _ := c.Get(ctx, 1, 1, dec); s == nil {
		t.Fatal("cache must work again")
	}
	if testutil.ToFloat64(m.breaker) != 0 {
		t.Fatal("breaker gauge must be 0 (closed)")
	}
}

func TestRedisDownIsFastMiss(t *testing.T) {
	ctx := context.Background()
	c, mr, _ := newTestCache(t)
	mr.Close()

	start := time.Now()
	for i := 0; i < 20; i++ {
		if s, _ := c.Get(ctx, 1, 1, dec); s != nil {
			t.Fatal("unexpected hit")
		}
	}
	// 3 failing calls (each bounded by dial timeout), the rest bypassed.
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("20 calls against a dead Redis took %v", d)
	}
	if c.Breaker().State() != breaker.Open {
		t.Fatalf("breaker = %v", c.Breaker().State())
	}
}

func TestCancelledCallerDoesNotCountAsRedisFailure(t *testing.T) {
	c, _, _ := newTestCache(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 10; i++ {
		_, _ = c.Get(ctx, 1, 1, dec)
	}
	if c.Breaker().State() != breaker.Closed {
		t.Fatal("client cancellations must not open the breaker")
	}
}

func TestPingAndConfig(t *testing.T) {
	mr := miniredis.RunT(t)
	cfg := testConfig(mr.Addr())
	rdb := NewClient(cfg)
	defer rdb.Close()
	if err := Ping(context.Background(), rdb, cfg, quiet()); err != nil {
		t.Fatal(err)
	}
	bad := testConfig("127.0.0.1:1")
	rdb2 := NewClient(bad)
	defer rdb2.Close()
	if err := Ping(context.Background(), rdb2, bad, quiet()); err == nil {
		t.Fatal("expected ping error")
	}

	for _, k := range []string{"REDIS_ADDR", "REDIS_DB", "REDIS_PASSWORD", "REPORT_CACHE_TTL", "BUDGETS_CACHE_TTL",
		"REDIS_DIAL_TIMEOUT", "REDIS_OP_TIMEOUT", "REDIS_BREAKER_FAILURES", "REDIS_BREAKER_COOLDOWN"} {
		t.Setenv(k, "")
	}
	got, err := ConfigFromEnv()
	if err != nil || got.Addr != "localhost:6379" || got.DB != 0 || got.ReportTTL != 30*time.Second ||
		got.BudgetsTTL != 20*time.Second || got.OpTimeout != 150*time.Millisecond || got.BreakerFailures != 5 {
		t.Fatalf("defaults: %+v %v", got, err)
	}
	t.Setenv("REDIS_DB", "2")
	t.Setenv("REDIS_PASSWORD", "secret")
	if got, err = ConfigFromEnv(); err != nil || got.DB != 2 || got.Password != "secret" {
		t.Fatalf("env: %+v %v", got, err)
	}
	t.Setenv("REDIS_BREAKER_FAILURES", "0")
	if _, err := ConfigFromEnv(); err == nil {
		t.Fatal("expected error for 0 failures")
	}
}
