// Command auth runs the Auth gRPC service (registration and JWT login).
package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	authv1 "expense-tracker/gen/auth/v1"
	"expense-tracker/internal/auth/domain"
	"expense-tracker/internal/auth/migrations"
	"expense-tracker/internal/auth/repository/postgres"
	"expense-tracker/internal/auth/transport/grpcserver"
	"expense-tracker/internal/auth/usecase"
	"expense-tracker/pkg/env"
	"expense-tracker/pkg/grpcx"
	"expense-tracker/pkg/jwt"
	"expense-tracker/pkg/migrate"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "auth:", err)
		os.Exit(1)
	}
}

func run() error {
	log := env.Logger("auth")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn, err := env.Required("DATABASE_URL")
	if err != nil {
		return err
	}
	secret, err := env.Required("JWT_SECRET")
	if err != nil {
		return err
	}
	ttl, err := env.Duration("JWT_TTL", 24*time.Hour)
	if err != nil {
		return err
	}
	iterations, err := env.Int("PASSWORD_HASH_ITERATIONS", 210000)
	if err != nil {
		return err
	}
	addr := env.String("AUTH_LISTEN_ADDR", ":9092")

	tokens, err := jwt.New(secret, ttl, env.String("JWT_ISSUER", "expense-tracker"))
	if err != nil {
		return err
	}

	if err := migrate.Up(dsn, migrations.FS, "goose_auth_version"); err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("postgres ping: %w", err)
	}

	svc := usecase.NewService(postgres.NewUsers(pool), domain.PasswordHasher{Iterations: iterations}, tokens)

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := grpc.NewServer(grpc.ChainUnaryInterceptor(grpcx.LoggingInterceptor(log)))
	authv1.RegisterAuthServiceServer(srv, grpcserver.New(svc, log))
	reflection.Register(srv)

	errCh := make(chan error, 1)
	go func() {
		log.Info("auth gRPC server started", "addr", addr)
		errCh <- srv.Serve(lis)
	}()
	select {
	case <-ctx.Done():
		srv.GracefulStop()
		return nil
	case err := <-errCh:
		return err
	}
}
