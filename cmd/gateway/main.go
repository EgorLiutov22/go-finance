// Command gateway runs the public HTTP API. It verifies JWT and proxies
// requests to Ledger and Auth over gRPC.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"expense-tracker/api"
	authv1 "expense-tracker/gen/auth/v1"
	ledgerv1 "expense-tracker/gen/ledger/v1"
	"expense-tracker/internal/gateway/grpcclient"
	"expense-tracker/internal/gateway/httpapi"
	"expense-tracker/pkg/env"
	"expense-tracker/pkg/jwt"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gateway:", err)
		os.Exit(1)
	}
}

func run() error {
	log := env.Logger("gateway")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	secret, err := env.Required("JWT_SECRET")
	if err != nil {
		return err
	}
	ttl, err := env.Duration("JWT_TTL", 24*time.Hour)
	if err != nil {
		return err
	}
	tokens, err := jwt.New(secret, ttl, env.String("JWT_ISSUER", "expense-tracker"))
	if err != nil {
		return err
	}
	timeout, err := env.Duration("GATEWAY_BACKEND_TIMEOUT", 10*time.Second)
	if err != nil {
		return err
	}

	dial := func(addr string) (*grpc.ClientConn, error) {
		return grpc.NewClient(addr,
			grpc.WithTransportCredentials(insecure.NewCredentials()),
			grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(64<<20), grpc.MaxCallSendMsgSize(16<<20)),
		)
	}
	ledgerConn, err := dial(env.String("LEDGER_GRPC_ADDR", "localhost:9091"))
	if err != nil {
		return fmt.Errorf("dial ledger: %w", err)
	}
	defer ledgerConn.Close()
	authConn, err := dial(env.String("AUTH_GRPC_ADDR", "localhost:9092"))
	if err != nil {
		return fmt.Errorf("dial auth: %w", err)
	}
	defer authConn.Close()

	h := &httpapi.Handler{
		Ledger:  grpcclient.NewLedger(ledgerv1.NewLedgerServiceClient(ledgerConn)),
		Auth:    grpcclient.NewAuth(authv1.NewAuthServiceClient(authConn)),
		Tokens:  tokens,
		Log:     log,
		Timeout: timeout,
		OpenAPI: api.OpenAPI,
	}

	addr := env.String("GATEWAY_HTTP_ADDR", ":8080")
	srv := &http.Server{
		Addr:              addr,
		Handler:           h.Routes(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second,
		WriteTimeout:      3 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}

	errCh := make(chan error, 1)
	go func() {
		log.Info("gateway HTTP server started", "addr", addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}
