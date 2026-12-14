// Package redis is Ledger's key-value cache on Redis (official go-redis client).
//
// Keys (the user id is in every key: the API is multi-user):
//
//	report:summary:<user>:v<N>:<from>:<to>  JSON отчёта, TTL REPORT_CACHE_TTL (30s).
//	                                        N — версия отчёта из PostgreSQL (report_versions),
//	                                        растёт в той же транзакции, что и запись.
//	budgets:all:<user>                      JSON списка бюджетов, TTL BUDGETS_CACHE_TTL (20s),
//	                                        DEL после SetBudget.
//
// Redis is optional: every call has a short timeout, no retries, and goes
// through a circuit breaker; any problem is a cache miss, never a failed request.
package redis

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	goredis "github.com/redis/go-redis/v9"

	"expense-tracker/pkg/env"
)

// Config is read from the environment.
type Config struct {
	Addr     string // REDIS_ADDR, default localhost:6379
	Password string // REDIS_PASSWORD, optional
	DB       int    // REDIS_DB, default 0

	ReportTTL  time.Duration // REPORT_CACHE_TTL, default 30s
	BudgetsTTL time.Duration // BUDGETS_CACHE_TTL, default 20s

	DialTimeout time.Duration // REDIS_DIAL_TIMEOUT, default 300ms
	OpTimeout   time.Duration // REDIS_OP_TIMEOUT (read/write/pool), default 150ms

	BreakerFailures int           // REDIS_BREAKER_FAILURES: consecutive errors to open, default 5
	BreakerCooldown time.Duration // REDIS_BREAKER_COOLDOWN: time before one probe, default 5s
}

// ConfigFromEnv loads Config with the defaults above.
func ConfigFromEnv() (Config, error) {
	cfg := Config{
		Addr:     env.String("REDIS_ADDR", "localhost:6379"),
		Password: env.String("REDIS_PASSWORD", ""),
	}
	var err error
	ints := []struct {
		key string
		def int
		dst *int
	}{
		{"REDIS_DB", 0, &cfg.DB},
		{"REDIS_BREAKER_FAILURES", 5, &cfg.BreakerFailures},
	}
	for _, v := range ints {
		if *v.dst, err = env.Int(v.key, v.def); err != nil {
			return cfg, err
		}
	}
	durs := []struct {
		key string
		def time.Duration
		dst *time.Duration
	}{
		{"REPORT_CACHE_TTL", 30 * time.Second, &cfg.ReportTTL},
		{"BUDGETS_CACHE_TTL", 20 * time.Second, &cfg.BudgetsTTL},
		{"REDIS_DIAL_TIMEOUT", 300 * time.Millisecond, &cfg.DialTimeout},
		{"REDIS_OP_TIMEOUT", 150 * time.Millisecond, &cfg.OpTimeout},
		{"REDIS_BREAKER_COOLDOWN", 5 * time.Second, &cfg.BreakerCooldown},
	}
	for _, v := range durs {
		if *v.dst, err = env.Duration(v.key, v.def); err != nil {
			return cfg, err
		}
	}
	if cfg.DB < 0 || cfg.BreakerFailures < 1 || cfg.ReportTTL <= 0 || cfg.BudgetsTTL <= 0 ||
		cfg.DialTimeout <= 0 || cfg.OpTimeout <= 0 || cfg.BreakerCooldown <= 0 {
		return cfg, fmt.Errorf("invalid redis config: %+v", cfg)
	}
	return cfg, nil
}

// NewClient builds a go-redis client tuned for a cache:
//   - MaxRetries -1: no retries (in go-redis v9 0 means the default of 3);
//   - short dial/read/write/pool timeouts instead of the defaults (5s dial, 3s read);
//   - ContextTimeoutEnabled: the caller's context deadline is respected too.
//
// The worst case for a hung Redis is one OpTimeout per request, and after
// BreakerFailures errors in a row not even that: the breaker bypasses Redis.
func NewClient(cfg Config) *goredis.Client {
	return goredis.NewClient(&goredis.Options{
		Addr:                  cfg.Addr,
		Password:              cfg.Password,
		DB:                    cfg.DB,
		DialTimeout:           cfg.DialTimeout,
		ReadTimeout:           cfg.OpTimeout,
		WriteTimeout:          cfg.OpTimeout,
		PoolTimeout:           cfg.OpTimeout,
		MaxRetries:            -1,
		ContextTimeoutEnabled: true,
	})
}

// Ping checks the connection at start and logs the result. A failure is not
// fatal: Ledger starts without cache and the breaker lets Redis back in once
// it is reachable.
func Ping(ctx context.Context, rdb *goredis.Client, cfg Config, log *slog.Logger) error {
	ctx, cancel := context.WithTimeout(ctx, cfg.DialTimeout+cfg.OpTimeout)
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		log.Warn("redis unavailable at start, working without cache until it recovers",
			"addr", cfg.Addr, "db", cfg.DB, "err", err)
		return err
	}
	log.Info("redis connected", "addr", cfg.Addr, "db", cfg.DB,
		"report_ttl", cfg.ReportTTL.String(), "budgets_ttl", cfg.BudgetsTTL.String(),
		"op_timeout", cfg.OpTimeout.String(), "breaker_failures", cfg.BreakerFailures)
	return nil
}
