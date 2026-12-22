package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/store/db"
)

// maxLedgerNameLen is the contract's CreateLedgerRequest.name maxLength.
const maxLedgerNameLen = 100

// createLedgerRequest is the contract's CreateLedgerRequest. Template is a
// pointer so that "no template" and an empty template name differ.
type createLedgerRequest struct {
	Name     string  `json:"name"`
	Template *string `json:"template"`
}

// ledgerResponse is the contract's Ledger.
type ledgerResponse struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	// ClosedThrough is the close watermark. It is always null until the
	// close log exists (W2-04) and periods can be closed (W4-02).
	ClosedThrough *string   `json:"closed_through"`
	CreatedAt     time.Time `json:"created_at"`
}

// createLedgerResponse is the contract's CreateLedgerResponse.
type createLedgerResponse struct {
	Ledger   ledgerResponse    `json:"ledger"`
	Accounts []accountResponse `json:"accounts"`
}

func toLedgerResponse(l db.Ledger) ledgerResponse {
	return ledgerResponse{ID: l.ID, Name: l.Name, CreatedAt: l.CreatedAt.UTC()}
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

	l, accounts, err := h.store.CreateLedger(r.Context(), tenant, req.Name, tmpl)
	var mismatch *store.AssetMismatchError
	switch {
	case errors.Is(err, store.ErrDuplicateLedgerName):
		problem.Write(w, r, problem.DuplicateCode, "A ledger with this name already exists.", nil)
		return
	case errors.As(err, &mismatch):
		errs.add("/template", "needs asset "+mismatch.Want.Code+
			" as a currency, but it is registered with another kind or scale")
		errs.reject(w, r)
		return
	case err != nil:
		h.internal(w, r, "create ledger", err)
		return
	}
	writeJSON(w, http.StatusCreated, createLedgerResponse{
		Ledger: toLedgerResponse(l), Accounts: toAccountResponses(accounts),
	})
}

// getLedger handles GET /v1/ledgers/{ledger_id}.
func (h *handlers) getLedger(w http.ResponseWriter, r *http.Request) {
	getByID(h, w, r, "ledger_id", func(ctx context.Context, tenant, id uuid.UUID) (ledgerResponse, error) {
		l, err := h.store.Ledger(ctx, tenant, id)
		return toLedgerResponse(l), err
	})
}
