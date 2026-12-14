// Command ledger runs the Ledger gRPC service.
package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	ledgerv1 "expense-tracker/gen/ledger/v1"
	rediscache "expense-tracker/internal/ledger/cache/redis"
	"expense-tracker/internal/ledger/migrations"
	"expense-tracker/internal/ledger/repository/postgres"
	"expense-tracker/internal/ledger/transport/grpcserver"
	"expense-tracker/internal/ledger/usecase"
	"expense-tracker/pkg/env"
	"expense-tracker/pkg/grpcx"
	"expense-tracker/pkg/migrate"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ledger:", err)
		os.Exit(1)
	}
}

func run() error {
	log := env.Logger("ledger")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn, err := env.Required("DATABASE_URL")
	if err != nil {
		return err
	}
	workers, err := env.Int("BULK_WORKERS", 4)
	if err != nil {
		return err
	}
	addr := env.String("LEDGER_LISTEN_ADDR", ":9091")

	if err := migrate.Up(dsn, migrations.FS, "goose_ledger_version"); err != nil {
		return err
	}
	log.Info("migrations applied")

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("postgres ping: %w", err)
	}

	// Prometheus metrics (cache hit/miss/error/bypass, breaker state, Go runtime).
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	metrics := rediscache.NewMetrics(reg)

	// Redis: optional key-value cache with TTL for reports and budget lists.
	// The client is always created; if Redis is down the breaker bypasses it
	// and requests are served from PostgreSQL.
	redisCfg, err := rediscache.ConfigFromEnv()
	if err != nil {
		return err
	}
	rdb := rediscache.NewClient(redisCfg)
	defer rdb.Close()
	_ = rediscache.Ping(ctx, rdb, redisCfg, log)
	cache := rediscache.New(rdb, redisCfg, metrics, log)

	svc := usecase.NewService(postgres.New(pool), cache, log, workers).WithBudgetCache(cache.BudgetCache())

	metricsAddr := env.String("LEDGER_METRICS_ADDR", ":9100")
	metricsSrv := &http.Server{
		Addr:              metricsAddr,
		Handler:           promhttp.HandlerFor(reg, promhttp.HandlerOpts{}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		log.Info("metrics server started", "addr", metricsAddr, "path", "/metrics")
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("metrics server failed", "err", err)
		}
	}()
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = metricsSrv.Shutdown(shutdownCtx)
	}()

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(grpcx.LoggingInterceptor(log)),
		grpc.MaxRecvMsgSize(16<<20),
		grpc.MaxSendMsgSize(64<<20),
	)
	ledgerv1.RegisterLedgerServiceServer(srv, grpcserver.New(svc, log))
	reflection.Register(srv)

	errCh := make(chan error, 1)
	go func() {
		log.Info("ledger gRPC server started", "addr", addr)
		errCh <- srv.Serve(lis)
	}()

	select {
	case <-ctx.Done():
		log.Info("shutting down")
		srv.GracefulStop()
		return nil
	case err := <-errCh:
		return err
	}
}
