package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"expense-tracker/pkg/jwt"
)

// fakeLedger records calls and returns canned results.
type fakeLedger struct {
	createErr   error
	lastCreate  TransactionInput
	lastUserID  int64
	summary     Summary
	lastImport  []byte
	lastBulkLen int
}

func (f *fakeLedger) CreateTransaction(_ context.Context, uid int64, in TransactionInput) (Transaction, error) {
	f.lastUserID, f.lastCreate = uid, in
	if f.createErr != nil {
		return Transaction{}, f.createErr
	}
	return Transaction{ID: 1, AmountCents: in.AmountCents, Category: in.Category, Description: in.Description, Date: in.Date}, nil
}
func (f *fakeLedger) ListTransactions(_ context.Context, uid int64, _ TransactionFilter) ([]Transaction, error) {
	f.lastUserID = uid
	return []Transaction{{ID: 1, AmountCents: 150050, Category: "food", Date: "2026-03-01"}}, nil
}
func (f *fakeLedger) UpsertBudget(_ context.Context, uid int64, c string, l int64) (Budget, error) {
	f.lastUserID = uid
	return Budget{Category: c, LimitCents: l}, nil
}
func (f *fakeLedger) ListBudgets(context.Context, int64) ([]Budget, error) {
	return []Budget{{Category: "food", LimitCents: 1000000}}, nil
}
func (f *fakeLedger) Summary(context.Context, int64, string, string) (Summary, error) {
	return f.summary, nil
}
func (f *fakeLedger) ExportCSV(context.Context, int64, TransactionFilter) ([]byte, error) {
	return []byte("id,date,category,amount,description\n"), nil
}
func (f *fakeLedger) ImportCSV(_ context.Context, _ int64, c []byte) (ImportResult, error) {
	f.lastImport = c
	return ImportResult{Total: 2, Created: 1, Failed: 1, Errors: []RowError{{Row: 3, Message: "date: bad"}}}, nil
}
func (f *fakeLedger) BulkCreate(_ context.Context, _ int64, items []TransactionInput) (ImportResult, error) {
	f.lastBulkLen = len(items)
	return ImportResult{Total: len(items), Created: len(items)}, nil
}

type fakeAuth struct{}

func (fakeAuth) Register(_ context.Context, email, _ string) (int64, error) {
	if email == "taken@example.com" {
		return 0, NewAPIError(http.StatusConflict, "already_exists", "email is already registered")
	}
	return 5, nil
}
func (fakeAuth) Login(_ context.Context, _, password string) (LoginResult, error) {
	if password != "supersecret" {
		return LoginResult{}, NewAPIError(http.StatusUnauthorized, "unauthorized", "invalid email or password")
	}
	return LoginResult{AccessToken: "t", TokenType: "Bearer", ExpiresAt: 1, UserID: 5}, nil
}

const testSecret = "0123456789abcdef0123456789abcdef"

func setup(t *testing.T) (*fakeLedger, http.Handler, string) {
	t.Helper()
	mgr, err := jwt.New(testSecret, time.Hour, "test")
	if err != nil {
		t.Fatal(err)
	}
	token, _, _ := mgr.Issue(42, "u@example.com")
	fl := &fakeLedger{}
	h := &Handler{
		Ledger: fl, Auth: fakeAuth{}, Tokens: mgr,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now: func() time.Time { return time.Date(2026, 3, 15, 10, 0, 0, 0, time.UTC) },
	}
	return fl, h.Routes(), token
}

func do(h http.Handler, method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code   string            `json:"code"`
			Fields map[string]string `json:"fields"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %s", rec.Body.String())
	}
	return body.Error.Code
}

func TestPingIsPublic(t *testing.T) {
	_, h, _ := setup(t)
	rec := do(h, http.MethodGet, "/ping", "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok"`) {
		t.Fatalf("ping: %d %s", rec.Code, rec.Body.String())
	}
}

func TestAuthMiddleware(t *testing.T) {
	_, h, token := setup(t)
	other, _ := jwt.New(strings.Repeat("z", 32), time.Hour, "test")
	foreign, _, _ := other.Issue(42, "")

	tests := []struct {
		name   string
		header string
		want   int
	}{
		{"no header", "", http.StatusUnauthorized},
		{"not bearer", "Basic abc", http.StatusUnauthorized},
		{"garbage token", "Bearer abc.def.ghi", http.StatusUnauthorized},
		{"foreign signature", "Bearer " + foreign, http.StatusUnauthorized},
		{"valid", "Bearer " + token, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/budgets", nil)
			if tt.header != "" {
				req.Header.Set("Authorization", tt.header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d", rec.Code, tt.want)
			}
			if tt.want == http.StatusUnauthorized && errorCode(t, rec) != "unauthorized" {
				t.Fatalf("body = %s", rec.Body.String())
			}
		})
	}
}

func TestCreateTransaction(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		backendErr error
		wantStatus int
		wantCode   string
	}{
		{"created", `{"amount":1500.5,"category":"Food","description":"lunch","date":"2026-03-01"}`, nil, 201, ""},
		{"amount as string with comma", `{"amount":"1 500,50","category":"food"}`, nil, 201, ""},
		{"invalid json", `{"amount":`, nil, 400, "invalid_json"},
		{"empty body", ``, nil, 400, "invalid_json"},
		{"missing amount", `{"category":"food"}`, nil, 400, "validation_error"},
		{"negative amount", `{"amount":-1,"category":"food"}`, nil, 400, "validation_error"},
		{"bad date", `{"amount":1,"category":"food","date":"01.03.2026"}`, nil, 400, "validation_error"},
		{"no category", `{"amount":1}`, nil, 400, "validation_error"},
		{"budget exceeded from ledger", `{"amount":1,"category":"food"}`, NewAPIError(409, "budget_exceeded", "budget exceeded"), 409, "budget_exceeded"},
		{"unexpected backend error", `{"amount":1,"category":"food"}`, errors.New("connection reset"), 500, "internal_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fl, h, token := setup(t)
			fl.createErr = tt.backendErr
			rec := do(h, http.MethodPost, "/api/transactions", token, tt.body)
			if rec.Code != tt.wantStatus {
				t.Fatalf("status = %d, want %d, body %s", rec.Code, tt.wantStatus, rec.Body.String())
			}
			if tt.wantCode != "" {
				if got := errorCode(t, rec); got != tt.wantCode {
					t.Fatalf("code = %q, want %q", got, tt.wantCode)
				}
				return
			}
			if fl.lastUserID != 42 {
				t.Fatalf("user id from token not propagated: %d", fl.lastUserID)
			}
			if fl.lastCreate.AmountCents != 150050 {
				t.Fatalf("amount cents = %d", fl.lastCreate.AmountCents)
			}
			if !strings.Contains(rec.Body.String(), `"amount":1500.5`) {
				t.Fatalf("body = %s", rec.Body.String())
			}
		})
	}
}

func TestCreateTransactionDefaultsDateToToday(t *testing.T) {
	fl, h, token := setup(t)
	rec := do(h, http.MethodPost, "/api/transactions", token, `{"amount":10,"category":"food"}`)
	if rec.Code != 201 || fl.lastCreate.Date != "2026-03-15" {
		t.Fatalf("status %d, date %q", rec.Code, fl.lastCreate.Date)
	}
}

func TestBudgets(t *testing.T) {
	_, h, token := setup(t)
	tests := []struct {
		name, method, body string
		want               int
	}{
		{"upsert", http.MethodPost, `{"category":"food","limit":10000}`, 201},
		{"zero limit", http.MethodPost, `{"category":"food","limit":0}`, 400},
		{"no category", http.MethodPost, `{"limit":5}`, 400},
		{"list", http.MethodGet, ``, 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(h, tt.method, "/api/budgets", token, tt.body)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

func TestSummary(t *testing.T) {
	fl, h, token := setup(t)
	fl.summary = Summary{From: "2026-03-01", To: "2026-03-31", TotalCents: 20000, Cached: true,
		Categories: []CategorySummary{{Category: "food", SpentCents: 12000, HasBudget: true, BudgetCents: 10000, BudgetUsedPercent: 120, Exceeded: true}, {Category: "fun", SpentCents: 8000}}}

	tests := []struct {
		name, query string
		want        int
	}{
		{"ok", "?from=2026-03-01&to=2026-03-31", 200},
		{"missing params", "", 400},
		{"bad format", "?from=2026/03/01&to=2026-03-31", 400},
		{"to before from", "?from=2026-03-31&to=2026-03-01", 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(h, http.MethodGet, "/api/reports/summary"+tt.query, token, "")
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body.String())
			}
			if tt.want != 200 {
				return
			}
			if rec.Header().Get("X-Cache") != "HIT" {
				t.Fatalf("X-Cache = %q", rec.Header().Get("X-Cache"))
			}
			var body summaryResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Total != 200 || body.Categories[0].Budget == nil || *body.Categories[0].Budget != 100 || body.Categories[1].Budget != nil {
				t.Fatalf("body = %s", rec.Body.String())
			}
		})
	}
}

func TestExportCSV(t *testing.T) {
	_, h, token := setup(t)
	rec := do(h, http.MethodGet, "/api/transactions/export.csv?from=2026-03-01", token, "")
	if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("status %d, content-type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec := do(h, http.MethodGet, "/api/transactions/export.csv?limit=abc", token, ""); rec.Code != 400 {
		t.Fatalf("bad limit status = %d", rec.Code)
	}
}

func TestImportCSV(t *testing.T) {
	fl, h, token := setup(t)
	csvData := "date,amount,category\n2026-03-01,100,food\n"

	// multipart upload
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "bank.csv")
	_, _ = fw.Write([]byte(csvData))
	_ = mw.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/transactions/import", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || string(fl.lastImport) != csvData {
		t.Fatalf("multipart: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"row":3`) {
		t.Fatalf("row errors missing: %s", rec.Body.String())
	}

	// raw text/csv body
	req = httptest.NewRequest(http.MethodPost, "/api/transactions/import", strings.NewReader(csvData))
	req.Header.Set("Content-Type", "text/csv")
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("raw: %d", rec.Code)
	}

	// empty
	if rec := do(h, http.MethodPost, "/api/transactions/import", token, "  "); rec.Code != 400 {
		t.Fatalf("empty: %d", rec.Code)
	}
}

func TestBulk(t *testing.T) {
	fl, h, token := setup(t)
	tests := []struct {
		name, body string
		want, n    int
	}{
		{"object form", `{"items":[{"amount":1,"category":"a"},{"amount":2,"category":"b"}]}`, 200, 2},
		{"array form", `[{"amount":1,"category":"a"}]`, 200, 1},
		{"empty", `{"items":[]}`, 400, 0},
		{"bad json", `[{`, 400, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fl.lastBulkLen = 0
			rec := do(h, http.MethodPost, "/api/transactions/bulk", token, tt.body)
			if rec.Code != tt.want || fl.lastBulkLen != tt.n {
				t.Fatalf("status %d (want %d), items %d (want %d): %s", rec.Code, tt.want, fl.lastBulkLen, tt.n, rec.Body.String())
			}
		})
	}
}

func TestAuthEndpoints(t *testing.T) {
	_, h, _ := setup(t)
	tests := []struct {
		name, path, body string
		want             int
	}{
		{"register", "/api/auth/register", `{"email":"new@example.com","password":"supersecret"}`, 201},
		{"register short password", "/api/auth/register", `{"email":"new@example.com","password":"1"}`, 400},
		{"register taken", "/api/auth/register", `{"email":"taken@example.com","password":"supersecret"}`, 409},
		{"login ok", "/api/auth/login", `{"email":"a@b.c","password":"supersecret"}`, 200},
		{"login wrong", "/api/auth/login", `{"email":"a@b.c","password":"nope-nope"}`, 401},
		{"login empty", "/api/auth/login", `{}`, 400},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(h, http.MethodPost, tt.path, "", tt.body)
			if rec.Code != tt.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tt.want, rec.Body.String())
			}
		})
	}
}

func TestUnknownRouteJSON404(t *testing.T) {
	_, h, _ := setup(t)
	rec := do(h, http.MethodGet, "/nope", "", "")
	if rec.Code != 404 || errorCode(t, rec) != "not_found" {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}
