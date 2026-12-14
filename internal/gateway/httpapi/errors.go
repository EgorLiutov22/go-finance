package httpapi

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
)

// APIError is rendered as the unified JSON error body:
//
//	{"error": {"code": "validation_error", "message": "...", "fields": {"amount": "..."}}}
type APIError struct {
	Status  int               `json:"-"`
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

func (e *APIError) Error() string { return e.Code + ": " + e.Message }

func NewAPIError(status int, code, message string) *APIError {
	return &APIError{Status: status, Code: code, Message: message}
}

func validationError(fields map[string]string) *APIError {
	return &APIError{Status: http.StatusBadRequest, Code: "validation_error", Message: "request validation failed", Fields: fields}
}

var (
	errUnauthorized = NewAPIError(http.StatusUnauthorized, "unauthorized", "missing or invalid bearer token")
	errNotFound     = NewAPIError(http.StatusNotFound, "not_found", "route not found")
)

type errorBody struct {
	Error *APIError `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, r *http.Request, log *slog.Logger, err error) {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		log.ErrorContext(r.Context(), "unhandled error", "err", err, "path", r.URL.Path)
		apiErr = NewAPIError(http.StatusInternalServerError, "internal_error", "internal server error")
	} else if apiErr.Status >= 500 {
		log.ErrorContext(r.Context(), "backend error", "err", err, "path", r.URL.Path)
	}
	writeJSON(w, apiErr.Status, errorBody{Error: apiErr})
}
