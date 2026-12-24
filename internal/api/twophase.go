package api

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/store"
)

// commitEntryRequest is the contract's CommitEntryRequest. Like
// createEntryRequest it is what the idempotency hash covers.
type commitEntryRequest struct {
	EffectiveDate string `json:"effective_date"`
	Description   string `json:"description"`
}

// voidEntryRequest is the contract's VoidEntryRequest.
type voidEntryRequest struct {
	Description string `json:"description"`
}

// commitEntry handles POST /v1/entries/{entry_id}/commit.
func (h *handlers) commitEntry(w http.ResponseWriter, r *http.Request) {
	var req commitEntryRequest
	if !decode.Body(w, r, &req) {
		return
	}
	var errs fieldErrors
	date := bodyDate("/effective_date", req.EffectiveDate, &errs)
	checkDescription(req.Description, &errs)
	if errs.reject(w, r) {
		return
	}
	h.actOn(w, r, "entry_id", "commit entry", req, func(ctx context.Context, m store.Idempotency, pending uuid.UUID) (store.Response, error) {
		in := store.ResolveInput{Pending: pending, EffectiveDate: date, Description: req.Description}
		in.CreatedBy, in.Traceparent = origin(ctx)
		in.MaySystem = maySystem(ctx)
		return h.store.CommitEntry(ctx, m, in, entryRenderer(ctx))
	})
}

// voidEntry handles POST /v1/entries/{entry_id}/void. The body is optional.
func (h *handlers) voidEntry(w http.ResponseWriter, r *http.Request) {
	var req voidEntryRequest
	if !decode.OptionalBody(w, r, &req) {
		return
	}
	var errs fieldErrors
	checkDescription(req.Description, &errs)
	if errs.reject(w, r) {
		return
	}
	h.actOn(w, r, "entry_id", "void entry", req, func(ctx context.Context, m store.Idempotency, pending uuid.UUID) (store.Response, error) {
		in := store.ResolveInput{Pending: pending, Description: req.Description}
		in.CreatedBy, in.Traceparent = origin(ctx)
		in.MaySystem = maySystem(ctx)
		return h.store.VoidEntry(ctx, m, in, entryRenderer(ctx))
	})
}

// actOn is what the actions on an existing entry or ledger share once the body
// is valid: work out the tenant, the id in the path (param) and the
// idempotency key, call run, and write its outcome. canonical is what the
// idempotency hash covers.
func (h *handlers) actOn(w http.ResponseWriter, r *http.Request, param, op string, canonical any,
	run func(ctx context.Context, m store.Idempotency, id uuid.UUID) (store.Response, error),
) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	id, ok := parseUUID(chi.URLParam(r, param))
	if !ok { // cannot name anything, see getByID
		problem.Write(w, r, problem.NotFound, notFoundDetail, nil)
		return
	}
	idem, err := idempotency(r, tenant, canonical)
	if err != nil {
		h.internal(w, r, op, err)
		return
	}
	resp, err := run(r.Context(), idem, id)
	h.writeOutcome(w, r, op, resp, err)
}
