package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/money"
	"github.com/pixmania2/bahi/internal/store"
)

// handlers holds what the business endpoints share.
type handlers struct {
	store *store.Store
	log   *slog.Logger
}

// Routes returns the function that registers every business endpoint, for
// Config.Routes. Each route names the one scope it needs; authentication
// and the Idempotency-Key check have already run for all of /v1.
func Routes(st *store.Store, log *slog.Logger) func(chi.Router) {
	h := &handlers{store: st, log: log}
	return func(v1 chi.Router) {
		read := v1.With(auth.RequireScope(auth.ScopeLedgerRead, log))
		write := v1.With(auth.RequireScope(auth.ScopeLedgerWrite, log))
		closing := v1.With(auth.RequireScope(auth.ScopeLedgerClose, log))

		write.Post("/assets", h.createAsset)
		write.Post("/ledgers", h.createLedger)
		read.Get("/ledgers/{ledger_id}", h.getLedger)
		closing.Post("/ledgers/{ledger_id}/close", h.closePeriod)
		write.Post("/accounts", h.createAccounts)
		read.Get("/accounts/{account_id}", h.getAccount)
		read.Get("/accounts/{account_id}/balance", h.getBalance)
		read.Get("/accounts/{account_id}/statement", h.getStatement)
		write.Post("/entries", h.createEntry)
		read.Get("/entries/{entry_id}", h.getEntry)
		write.Post("/entries/{entry_id}/commit", h.commitEntry)
		write.Post("/entries/{entry_id}/void", h.voidEntry)
		write.Post("/entries/{entry_id}/reverse", h.reverseEntry)
	}
}

// notFoundDetail is the one answer for an id that does not exist and an id
// that belongs to another tenant (ADR-0010).
const notFoundDetail = "Not found, or not accessible with this API key."

// tenant returns the tenant of the authenticated principal. On failure it
// has written the 500 response: authentication always sets a valid tenant,
// so anything else is a bug.
func (h *handlers) tenant(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	p, _ := auth.FromContext(r.Context())
	id, err := uuid.Parse(p.TenantID)
	if err != nil {
		h.internal(w, r, "tenant of principal", err)
		return uuid.Nil, false
	}
	return id, true
}

// internal logs err and answers 500 without any detail of it, or 503 if the
// only problem is that no database connection was free.
func (h *handlers) internal(w http.ResponseWriter, r *http.Request, op string, err error) {
	if errors.Is(err, store.ErrPoolTimeout) {
		h.log.WarnContext(r.Context(), "no database connection was free", slog.String("op", op), slog.String("error", err.Error()))
		problem.WriteBusy(w, r, "The ledger is busy. Nothing was stored. Retry later.")
		return
	}
	h.log.ErrorContext(r.Context(), "request failed", slog.String("op", op), slog.String("error", err.Error()))
	problem.Write(w, r, problem.Internal, "", nil)
}

// getByID runs a GET /{param} endpoint: read the tenant and the id, load
// the row, and answer 200 or 404. An id that is not a UUID cannot name
// anything, so it answers 404 like any other unknown id.
//
// T is the response type; load returns store.ErrNotFound for no row.
func getByID[T any](h *handlers, w http.ResponseWriter, r *http.Request, param string,
	load func(ctx context.Context, tenant, id uuid.UUID) (T, error),
) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	id, ok := parseUUID(chi.URLParam(r, param))
	if !ok {
		problem.Write(w, r, problem.NotFound, notFoundDetail, nil)
		return
	}
	body, err := load(r.Context(), tenant, id)
	if isNotFound(err) {
		problem.Write(w, r, problem.NotFound, notFoundDetail, nil)
		return
	}
	if errors.Is(err, money.ErrOverflow) {
		// Its own line, because it is not an outage: an account's totals are
		// too large to report. No amounts or ids in the log (design §11).
		h.log.ErrorContext(r.Context(), "balance does not fit in 64 bits", slog.String("error", err.Error()))
		problem.Write(w, r, problem.Internal, "", nil)
		return
	}
	if err != nil {
		h.internal(w, r, "get by id", err)
		return
	}
	writeJSON(w, http.StatusOK, body)
}
