package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/store/db"
)

// maxLedgerNameLen is the contract's CreateLedgerRequest.name maxLength.
const maxLedgerNameLen = 100

// createLedgerRequest is the contract's CreateLedgerRequest. Template is a
// pointer so that "no template" and an empty template name differ. Like
// createEntryRequest it is what the idempotency hash covers.
type createLedgerRequest struct {
	Name     string  `json:"name"`
	Template *string `json:"template"`
}

// ledgerResponse is the contract's Ledger.
type ledgerResponse struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	// ClosedThrough is the close watermark, null if the ledger was never
	// closed.
	ClosedThrough *string   `json:"closed_through"`
	CreatedAt     time.Time `json:"created_at"`
}

// createLedgerResponse is the contract's CreateLedgerResponse.
type createLedgerResponse struct {
	Ledger   ledgerResponse    `json:"ledger"`
	Accounts []accountResponse `json:"accounts"`
}

// closePeriodRequest is the contract's ClosePeriodRequest. Like
// createEntryRequest it is what the idempotency hash covers.
type closePeriodRequest struct {
	ClosedThrough string `json:"closed_through"`
}

// periodCloseResponse is the contract's PeriodClose.
type periodCloseResponse struct {
	LedgerID              uuid.UUID `json:"ledger_id"`
	ClosedThrough         string    `json:"closed_through"`
	PreviousClosedThrough *string   `json:"previous_closed_through"`
	ClosedAt              time.Time `json:"closed_at"`
	ClosedBy              string    `json:"closed_by"`
}

func toLedgerResponse(l db.Ledger, closedThrough ledger.Date) ledgerResponse {
	return ledgerResponse{ID: l.ID, Name: l.Name, ClosedThrough: dateOrNull(closedThrough), CreatedAt: l.CreatedAt.UTC()}
}

func dateOrNull(d ledger.Date) *string {
	if d.IsZero() {
		return nil
	}
	s := d.String()
	return &s
}

// createLedger handles POST /v1/ledgers.
func (h *handlers) createLedger(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req createLedgerRequest
	if !decode.Body(w, r, &req) {
		return
	}
	var errs fieldErrors
	if reason := ledger.CheckName(req.Name, maxLedgerNameLen); reason != "" {
		errs.add("/name", reason)
	}
	var tmpl *ledger.Template
	if req.Template != nil {
		t, ok := ledger.TemplateByName(*req.Template)
		if !ok {
			errs.add("/template", "is not a known chart template")
		}
		tmpl = &t
	}
	if errs.reject(w, r) {
		return
	}

	idem, err := idempotency(r, tenant, req)
	if err != nil {
		h.internal(w, r, "create ledger", err)
		return
	}
	resp, err := h.store.CreateLedger(r.Context(), idem, req.Name, tmpl, creationRenderer(r.Context(), func(l store.NewLedger) any {
		return createLedgerResponse{
			Ledger: toLedgerResponse(l.Ledger, ledger.Date{}), Accounts: toAccountResponses(l.Accounts),
		}
	}))
	var mismatch *store.AssetMismatchError
	if errors.As(err, &mismatch) {
		errs.add("/template", "needs asset "+mismatch.Want.Code+
			" as a currency, but it is registered with another kind or scale")
		errs.reject(w, r)
		return
	}
	h.writeOutcome(w, r, "create ledger", resp, err)
}

// getLedger handles GET /v1/ledgers/{ledger_id}.
func (h *handlers) getLedger(w http.ResponseWriter, r *http.Request) {
	getByID(h, w, r, "ledger_id", func(ctx context.Context, tenant, id uuid.UUID) (ledgerResponse, error) {
		l, err := h.store.Ledger(ctx, tenant, id)
		return toLedgerResponse(l.Ledger, l.ClosedThrough), err
	})
}

// closePeriod handles POST /v1/ledgers/{ledger_id}/close.
func (h *handlers) closePeriod(w http.ResponseWriter, r *http.Request) {
	var req closePeriodRequest
	if !decode.Body(w, r, &req) {
		return
	}
	var errs fieldErrors
	date := bodyDate("/closed_through", req.ClosedThrough, &errs)
	if errs.reject(w, r) {
		return
	}
	h.actOn(w, r, "ledger_id", "close period", req, func(ctx context.Context, m store.Idempotency, id uuid.UUID) (store.Response, error) {
		in := store.CloseInput{LedgerID: id, ClosedThrough: date}
		in.ClosedBy, in.Traceparent = origin(ctx)
		return h.store.ClosePeriod(ctx, m, in, store.CloseRenderer{
			Closed: func(c store.PeriodClose) (store.Response, error) {
				return jsonResponse(http.StatusCreated, periodCloseResponse{
					LedgerID: c.LedgerID, ClosedThrough: c.ClosedThrough.String(),
					PreviousClosedThrough: dateOrNull(c.Previous), ClosedAt: c.ClosedAt, ClosedBy: c.ClosedBy,
				})
			},
			Failure: func(err error) (store.Response, bool) { return businessFailure(ctx, err) },
		})
	})
}
