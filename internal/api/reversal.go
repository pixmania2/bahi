package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/store"
)

// reverseEntryRequest is the contract's ReverseEntryRequest. Like
// createEntryRequest it is what the idempotency hash covers.
type reverseEntryRequest struct {
	EffectiveDate string `json:"effective_date"`
	Description   string `json:"description"`
}

// reverseEntry handles POST /v1/entries/{entry_id}/reverse.
func (h *handlers) reverseEntry(w http.ResponseWriter, r *http.Request) {
	var req reverseEntryRequest
	if !decode.Body(w, r, &req) {
		return
	}
	var errs fieldErrors
	date := bodyDate("/effective_date", req.EffectiveDate, &errs)
	checkDescription(req.Description, &errs)
	if errs.reject(w, r) {
		return
	}
	h.actOn(w, r, "entry_id", "reverse entry", req, func(ctx context.Context, m store.Idempotency, original uuid.UUID) (store.Response, error) {
		in := store.ReverseInput{Original: original, EffectiveDate: date, Description: req.Description}
		in.CreatedBy, in.Traceparent = origin(ctx)
		in.MaySystem = maySystem(ctx)
		return h.store.ReverseEntry(ctx, m, in, entryRenderer(ctx))
	})
}
