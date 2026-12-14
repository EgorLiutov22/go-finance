package grpcclient

import (
	"errors"
	"net/http"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"expense-tracker/internal/gateway/httpapi"
)

func TestMapError(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{"invalid argument", status.Error(codes.InvalidArgument, "amount: must be > 0"), http.StatusBadRequest, "validation_error"},
		{"budget exceeded", status.Error(codes.FailedPrecondition, "budget exceeded"), http.StatusConflict, "budget_exceeded"},
		{"already exists", status.Error(codes.AlreadyExists, "email taken"), http.StatusConflict, "already_exists"},
		{"unauthenticated", status.Error(codes.Unauthenticated, "bad creds"), http.StatusUnauthorized, "unauthorized"},
		{"unavailable", status.Error(codes.Unavailable, "down"), http.StatusServiceUnavailable, "service_unavailable"},
		{"deadline", status.Error(codes.DeadlineExceeded, "slow"), http.StatusGatewayTimeout, "timeout"},
		{"internal", status.Error(codes.Internal, "secret details"), http.StatusInternalServerError, "internal_error"},
		{"plain error", errors.New("boom"), http.StatusInternalServerError, "internal_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var apiErr *httpapi.APIError
			if !errors.As(MapError(tt.err), &apiErr) {
				t.Fatal("expected *APIError")
			}
			if apiErr.Status != tt.wantStatus || apiErr.Code != tt.wantCode {
				t.Fatalf("got %d %s, want %d %s", apiErr.Status, apiErr.Code, tt.wantStatus, tt.wantCode)
			}
			if tt.wantStatus == 500 && apiErr.Message != "internal server error" {
				t.Fatalf("internal details leaked: %q", apiErr.Message)
			}
		})
	}
}
