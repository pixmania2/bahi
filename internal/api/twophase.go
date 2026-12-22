package api

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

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
	in := store.ResolveInput{EffectiveDate: bodyDate(req.EffectiveDate, &errs), Description: req.Description}
	checkDescription(req.Description, &errs)
	if errs.reject(w, r) {
		return
	}
	h.resolveEntry(w, r, "commit entry", req, in, h.store.CommitEntry)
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
	h.resolveEntry(w, r, "void entry", req, store.ResolveInput{Description: req.Description}, h.store.VoidEntry)
}

// resolveEntry is what commit and void share once the body is valid. run is
// the store method to call; Go lets a method of a value be passed as a
// function.
func (h *handlers) resolveEntry(w http.ResponseWriter, r *http.Request, op string, canonical any, in store.ResolveInput,
	run func(context.Context, store.Idempotency, store.ResolveInput, store.EntryRenderer) (store.Response, error),
) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	in.Pending, ok = parseUUID(chi.URLParam(r, "entry_id"))
	if !ok { // cannot name anything, see getByID
		problem.Write(w, r, problem.NotFound, notFoundDetail, nil)
		return
	}
	idem, err := idempotency(r, tenant, canonical)
	if err != nil {
		h.internal(w, r, op, err)
		return
	}
	ctx := r.Context()
	in.CreatedBy, in.Traceparent = origin(ctx)
	resp, err := run(ctx, idem, in, entryRenderer(ctx))
	h.writeOutcome(w, r, op, resp, err)
}
