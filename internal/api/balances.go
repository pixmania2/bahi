package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
)

// balanceResponse is the contract's Balance.
type balanceResponse struct {
	AccountID      uuid.UUID     `json:"account_id"`
	Asset          string        `json:"asset"`
	DebitsPosted   decode.Amount `json:"debits_posted"`
	CreditsPosted  decode.Amount `json:"credits_posted"`
	DebitsPending  decode.Amount `json:"debits_pending"`
	CreditsPending decode.Amount `json:"credits_pending"`
	BalanceMinor   decode.Amount `json:"balance_minor"`
	AvailableMinor decode.Amount `json:"available_minor"`
	Version        int64         `json:"version"`
}

// asOfBalanceResponse is the contract's AsOfBalance. It has no pending
// amounts and no version: those exist only for the present.
type asOfBalanceResponse struct {
	AccountID     uuid.UUID     `json:"account_id"`
	Asset         string        `json:"asset"`
	AsOf          string        `json:"as_of"`
	DebitsPosted  decode.Amount `json:"debits_posted"`
	CreditsPosted decode.Amount `json:"credits_posted"`
	BalanceMinor  decode.Amount `json:"balance_minor"`
}

// getBalance handles GET /v1/accounts/{account_id}/balance, with and without
// as_of.
func (h *handlers) getBalance(w http.ResponseWriter, r *http.Request) {
	q, errs := queryParams(r, "as_of")
	if !q.Has("as_of") {
		if errs.rejectQuery(w, r) {
			return
		}
		getByID(h, w, r, "account_id", func(ctx context.Context, tenant, id uuid.UUID) (balanceResponse, error) {
			b, err := h.store.Balance(ctx, tenant, id)
			return balanceResponse{
				AccountID: b.AccountID, Asset: b.Asset,
				DebitsPosted: decode.Amount(b.DebitsPosted), CreditsPosted: decode.Amount(b.CreditsPosted),
				DebitsPending: decode.Amount(b.DebitsPending), CreditsPending: decode.Amount(b.CreditsPending),
				BalanceMinor: decode.Amount(b.Posted), AvailableMinor: decode.Amount(b.Available),
				Version: b.Version,
			}, err
		})
		return
	}

	asOf := queryDate(q, "as_of", &errs)
	if errs.rejectQuery(w, r) {
		return
	}
	getByID(h, w, r, "account_id", func(ctx context.Context, tenant, id uuid.UUID) (asOfBalanceResponse, error) {
		b, err := h.store.BalanceAsOf(ctx, tenant, id, asOf)
		return asOfBalanceResponse{
			AccountID: b.AccountID, Asset: b.Asset, AsOf: asOf.String(),
			DebitsPosted: decode.Amount(b.Debits), CreditsPosted: decode.Amount(b.Credits),
			BalanceMinor: decode.Amount(b.Posted),
		}, err
	})
}
