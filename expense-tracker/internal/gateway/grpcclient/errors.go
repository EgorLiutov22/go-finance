// Package grpcclient adapts the Ledger and Auth gRPC clients to the Gateway
// ports and maps gRPC status codes to HTTP errors.
package grpcclient

import (
	"context"
	"errors"
	"net/http"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"expense-tracker/internal/gateway/httpapi"
)

// httpByCode is the gRPC → HTTP mapping used for every proxied call.
var httpByCode = map[codes.Code]struct {
	status int
	code   string
}{
	codes.InvalidArgument:    {http.StatusBadRequest, "validation_error"},
	codes.FailedPrecondition: {http.StatusConflict, "budget_exceeded"},
	codes.AlreadyExists:      {http.StatusConflict, "already_exists"},
	codes.NotFound:           {http.StatusNotFound, "not_found"},
	codes.Unauthenticated:    {http.StatusUnauthorized, "unauthorized"},
	codes.PermissionDenied:   {http.StatusForbidden, "forbidden"},
	codes.ResourceExhausted:  {http.StatusTooManyRequests, "too_many_requests"},
	codes.DeadlineExceeded:   {http.StatusGatewayTimeout, "timeout"},
	codes.Canceled:           {http.StatusRequestTimeout, "cancelled"},
	codes.Unavailable:        {http.StatusServiceUnavailable, "service_unavailable"},
	codes.Unimplemented:      {http.StatusNotImplemented, "not_implemented"},
}

// MapError converts a gRPC error into *httpapi.APIError.
func MapError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return httpapi.NewAPIError(http.StatusGatewayTimeout, "timeout", "backend timeout")
	}
	st, ok := status.FromError(err)
	if !ok {
		return httpapi.NewAPIError(http.StatusInternalServerError, "internal_error", "internal server error")
	}
	if m, ok := httpByCode[st.Code()]; ok {
		return httpapi.NewAPIError(m.status, m.code, st.Message())
	}
	// Internal, Unknown, DataLoss…: do not leak backend details.
	return httpapi.NewAPIError(http.StatusInternalServerError, "internal_error", "internal server error")
}
