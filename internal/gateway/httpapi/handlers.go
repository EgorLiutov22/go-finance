package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	maxJSONBody   = 1 << 20  // 1 MB
	maxBulkBody   = 8 << 20  // 8 MB
	maxUploadBody = 10 << 20 // 10 MB
)

// Handler holds HTTP dependencies.
type Handler struct {
	Ledger      LedgerClient
	Auth        AuthClient
	Tokens      TokenVerifier
	Log         *slog.Logger
	Timeout     time.Duration // per-request backend timeout
	BulkTimeout time.Duration // import / bulk timeout
	OpenAPI     []byte        // served at /swagger/openapi.yaml
	Now         func() time.Time
}

// Routes builds the router (Go 1.22+ method patterns).
func (h *Handler) Routes() http.Handler {
	if h.Now == nil {
		h.Now = time.Now
	}
	if h.Timeout == 0 {
		h.Timeout = 10 * time.Second
	}
	if h.BulkTimeout == 0 {
		h.BulkTimeout = 2 * time.Minute
	}
	mux := http.NewServeMux()
	auth := func(f http.HandlerFunc) http.Handler { return RequireAuth(h.Tokens, h.Log, f) }

	// Public
	mux.HandleFunc("GET /ping", h.ping)
	mux.HandleFunc("POST /api/auth/register", h.register)
	mux.HandleFunc("POST /api/auth/login", h.login)
	mux.HandleFunc("GET /swagger/openapi.yaml", h.openAPI)
	mux.HandleFunc("GET /docs", h.swaggerUI)

	// Protected (JWT)
	mux.Handle("POST /api/transactions", auth(h.createTransaction))
	mux.Handle("GET /api/transactions", auth(h.listTransactions))
	mux.Handle("GET /api/transactions/export.csv", auth(h.exportCSV))
	mux.Handle("POST /api/transactions/import", auth(h.importCSV))
	mux.Handle("POST /api/transactions/bulk", auth(h.bulkCreate))
	mux.Handle("POST /api/budgets", auth(h.upsertBudget))
	mux.Handle("GET /api/budgets", auth(h.listBudgets))
	mux.Handle("GET /api/reports/summary", auth(h.summary))

	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { writeError(w, r, h.Log, errNotFound) })
	return Logging(h.Log, mux)
}

func (h *Handler) ping(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// ---- auth ----

func (h *Handler) register(w http.ResponseWriter, r *http.Request) {
	var req credentialsRequest
	if !h.decode(w, r, &req, maxJSONBody) {
		return
	}
	if fields := validateCredentials(req); len(fields) > 0 {
		writeError(w, r, h.Log, validationError(fields))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.Timeout)
	defer cancel()
	id, err := h.Auth.Register(ctx, req.Email, req.Password)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"user_id": id, "email": strings.ToLower(strings.TrimSpace(req.Email))})
}

func (h *Handler) login(w http.ResponseWriter, r *http.Request) {
	var req credentialsRequest
	if !h.decode(w, r, &req, maxJSONBody) {
		return
	}
	if strings.TrimSpace(req.Email) == "" || req.Password == "" {
		writeError(w, r, h.Log, validationError(map[string]string{"email": "email and password are required"}))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.Timeout)
	defer cancel()
	res, err := h.Auth.Login(ctx, req.Email, req.Password)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": res.AccessToken, "token_type": res.TokenType,
		"expires_at": res.ExpiresAt, "user_id": res.UserID,
	})
}

func validateCredentials(req credentialsRequest) map[string]string {
	fields := map[string]string{}
	email := strings.TrimSpace(req.Email)
	if email == "" || !strings.Contains(email, "@") {
		fields["email"] = "must be a valid email address"
	}
	if len(req.Password) < 8 {
		fields["password"] = "must be at least 8 characters"
	}
	return fields
}

// ---- transactions ----

func (h *Handler) createTransaction(w http.ResponseWriter, r *http.Request) {
	var req transactionRequest
	if !h.decode(w, r, &req, maxJSONBody) {
		return
	}
	in, fields := req.validate(h.Now())
	if len(fields) > 0 {
		writeError(w, r, h.Log, validationError(fields))
		return
	}
	uid, _ := UserIDFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), h.Timeout)
	defer cancel()
	tx, err := h.Ledger.CreateTransaction(ctx, uid, in)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, toTransactionResponse(tx))
}

func (h *Handler) listTransactions(w http.ResponseWriter, r *http.Request) {
	f, fields := parseFilter(r)
	if len(fields) > 0 {
		writeError(w, r, h.Log, validationError(fields))
		return
	}
	uid, _ := UserIDFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), h.Timeout)
	defer cancel()
	txs, err := h.Ledger.ListTransactions(ctx, uid, f)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	items := make([]transactionResponse, 0, len(txs))
	for _, t := range txs {
		items = append(items, toTransactionResponse(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "count": len(items)})
}

func (h *Handler) exportCSV(w http.ResponseWriter, r *http.Request) {
	f, fields := parseFilter(r)
	if len(fields) > 0 {
		writeError(w, r, h.Log, validationError(fields))
		return
	}
	uid, _ := UserIDFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), h.BulkTimeout)
	defer cancel()
	data, err := h.Ledger.ExportCSV(ctx, uid, f)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="transactions.csv"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// importCSV accepts either multipart/form-data with a "file" field or a raw
// text/csv body.
func (h *Handler) importCSV(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBody)
	var content []byte
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType == "multipart/form-data" {
		file, _, err := r.FormFile("file")
		if err != nil {
			writeError(w, r, h.Log, validationError(map[string]string{"file": "multipart field \"file\" is required"}))
			return
		}
		defer file.Close()
		content, err = io.ReadAll(file)
		if err != nil {
			writeError(w, r, h.Log, bodyError(err))
			return
		}
	} else {
		var err error
		content, err = io.ReadAll(r.Body)
		if err != nil {
			writeError(w, r, h.Log, bodyError(err))
			return
		}
	}
	if len(strings.TrimSpace(string(content))) == 0 {
		writeError(w, r, h.Log, validationError(map[string]string{"file": "csv is empty"}))
		return
	}
	uid, _ := UserIDFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), h.BulkTimeout)
	defer cancel()
	res, err := h.Ledger.ImportCSV(ctx, uid, content)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toImportResponse(res))
}

// bulkCreate accepts {"items":[...]} or a bare JSON array.
func (h *Handler) bulkCreate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxBulkBody)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, r, h.Log, bodyError(err))
		return
	}
	var req bulkRequest
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "[") {
		err = json.Unmarshal(raw, &req.Items)
	} else {
		err = json.Unmarshal(raw, &req)
	}
	if err != nil {
		writeError(w, r, h.Log, NewAPIError(http.StatusBadRequest, "invalid_json", err.Error()))
		return
	}
	if len(req.Items) == 0 || len(req.Items) > 10000 {
		writeError(w, r, h.Log, validationError(map[string]string{"items": "must contain 1..10000 items"}))
		return
	}
	now := h.Now()
	items := make([]TransactionInput, len(req.Items))
	for i, it := range req.Items {
		// Invalid items are still sent: Ledger reports them per row in the summary.
		items[i], _ = it.validate(now)
	}
	uid, _ := UserIDFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), h.BulkTimeout)
	defer cancel()
	res, err := h.Ledger.BulkCreate(ctx, uid, items)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	writeJSON(w, http.StatusOK, toImportResponse(res))
}

// ---- budgets ----

func (h *Handler) upsertBudget(w http.ResponseWriter, r *http.Request) {
	var req budgetRequest
	if !h.decode(w, r, &req, maxJSONBody) {
		return
	}
	if fields := req.validate(); len(fields) > 0 {
		writeError(w, r, h.Log, validationError(fields))
		return
	}
	uid, _ := UserIDFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), h.Timeout)
	defer cancel()
	b, err := h.Ledger.UpsertBudget(ctx, uid, strings.TrimSpace(req.Category), req.Limit.Cents)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	writeJSON(w, http.StatusCreated, budgetResponse{Category: b.Category, Limit: float64(b.LimitCents) / 100, UpdatedAt: b.UpdatedAt})
}

func (h *Handler) listBudgets(w http.ResponseWriter, r *http.Request) {
	uid, _ := UserIDFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), h.Timeout)
	defer cancel()
	bs, err := h.Ledger.ListBudgets(ctx, uid)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	items := make([]budgetResponse, 0, len(bs))
	for _, b := range bs {
		items = append(items, budgetResponse{Category: b.Category, Limit: float64(b.LimitCents) / 100, UpdatedAt: b.UpdatedAt})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "count": len(items)})
}

// ---- reports ----

func (h *Handler) summary(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	from, to := q.Get("from"), q.Get("to")
	fields := map[string]string{}
	fd, err1 := time.Parse(dateLayout, from)
	td, err2 := time.Parse(dateLayout, to)
	if err1 != nil {
		fields["from"] = "is required, format YYYY-MM-DD"
	}
	if err2 != nil {
		fields["to"] = "is required, format YYYY-MM-DD"
	}
	if err1 == nil && err2 == nil && td.Before(fd) {
		fields["to"] = "must not be before from"
	}
	if len(fields) > 0 {
		writeError(w, r, h.Log, validationError(fields))
		return
	}
	uid, _ := UserIDFrom(r.Context())
	ctx, cancel := context.WithTimeout(r.Context(), h.Timeout)
	defer cancel()
	s, err := h.Ledger.Summary(ctx, uid, from, to)
	if err != nil {
		writeError(w, r, h.Log, err)
		return
	}
	if s.Cached {
		w.Header().Set("X-Cache", "HIT")
	} else {
		w.Header().Set("X-Cache", "MISS")
	}
	writeJSON(w, http.StatusOK, toSummaryResponse(s))
}

// ---- docs ----

func (h *Handler) openAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
	_, _ = w.Write(h.OpenAPI)
}

const swaggerHTML = `<!doctype html>
<html><head><meta charset="utf-8"><title>Expense Tracker API</title>
<link rel="stylesheet" href="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5/swagger-ui.css"></head>
<body><div id="ui"></div>
<script src="https://cdn.jsdelivr.net/npm/swagger-ui-dist@5/swagger-ui-bundle.js"></script>
<script>SwaggerUIBundle({url: "/swagger/openapi.yaml", dom_id: "#ui"});</script>
</body></html>`

func (h *Handler) swaggerUI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, swaggerHTML)
}

// ---- helpers ----

func (h *Handler) decode(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			writeError(w, r, h.Log, NewAPIError(http.StatusBadRequest, "invalid_json", "request body is empty"))
			return false
		}
		writeError(w, r, h.Log, bodyError(err))
		return false
	}
	return true
}

func bodyError(err error) *APIError {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return NewAPIError(http.StatusRequestEntityTooLarge, "payload_too_large", "request body is too large")
	}
	return NewAPIError(http.StatusBadRequest, "invalid_json", err.Error())
}

func parseFilter(r *http.Request) (TransactionFilter, map[string]string) {
	q := r.URL.Query()
	f := TransactionFilter{From: q.Get("from"), To: q.Get("to"), Category: q.Get("category")}
	fields := map[string]string{}
	for name, val := range map[string]string{"from": f.From, "to": f.To} {
		if val != "" {
			if _, err := time.Parse(dateLayout, val); err != nil {
				fields[name] = "must be a date in YYYY-MM-DD format"
			}
		}
	}
	for name, dst := range map[string]*int{"limit": &f.Limit, "offset": &f.Offset} {
		if v := q.Get(name); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				fields[name] = "must be a non-negative integer"
			}
			*dst = n
		}
	}
	if f.Limit > 1000 {
		fields["limit"] = "must be at most 1000"
	}
	return f, fields
}
