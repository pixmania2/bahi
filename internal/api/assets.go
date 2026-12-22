package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/money"
	"github.com/pixmania2/bahi/internal/store"
)

// createAssetRequest is the contract's CreateAssetRequest. Scale is a
// pointer so that a missing scale is not read as 0, which is a valid scale.
type createAssetRequest struct {
	Code  string `json:"code"`
	Kind  string `json:"kind"`
	Scale *int8  `json:"scale"`
}

// assetResponse is the contract's Asset.
type assetResponse struct {
	Code      string    `json:"code"`
	Kind      string    `json:"kind"`
	Scale     int16     `json:"scale"`
	CreatedAt time.Time `json:"created_at"`
}

// createAsset handles POST /v1/assets.
func (h *handlers) createAsset(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req createAssetRequest
	if !decode.Body(w, r, &req) {
		return
	}
	asset, errs := req.toAsset()
	if errs.reject(w, r) {
		return
	}

	a, err := h.store.CreateAsset(r.Context(), tenant, asset)
	if errors.Is(err, store.ErrDuplicateAsset) {
		problem.Write(w, r, problem.DuplicateCode, "Asset code "+asset.Code+" is already registered.", nil)
		return
	}
	if err != nil {
		h.internal(w, r, "create asset", err)
		return
	}
	writeJSON(w, http.StatusCreated, assetResponse{
		Code: a.Code, Kind: a.Kind, Scale: a.Scale, CreatedAt: a.CreatedAt.UTC(),
	})
}

// toAsset validates the request with money.Asset.Validate and points the
// error at the field it is about.
func (req createAssetRequest) toAsset() (money.Asset, fieldErrors) {
	var errs fieldErrors
	if req.Scale == nil {
		errs.add("/scale", "is required")
		return money.Asset{}, errs
	}
	a := money.Asset{Code: req.Code, Kind: money.Kind(req.Kind), Scale: *req.Scale}
	switch err := a.Validate(); {
	case err == nil:
	case errors.Is(err, money.ErrInvalidCode):
		errs.add("/code", "must be 1 to 32 characters from A-Z, 0-9, '.', '_' and '-', starting with a letter or digit")
	case errors.Is(err, money.ErrInvalidKind):
		errs.add("/kind", "must be currency or security")
	case errors.Is(err, money.ErrReservedCode):
		errs.add("/code", "is a currency code and cannot name a security")
	case errors.Is(err, money.ErrInvalidScale):
		errs.add("/scale", "must be between 0 and 8")
	case errors.Is(err, money.ErrUnknownCurrency):
		errs.add("/code", "is not a supported ISO 4217 currency code")
	case errors.Is(err, money.ErrCurrencyScale):
		errs.add("/scale", "does not match the ISO 4217 scale of this currency")
	default:
		errs.add("", "is not a valid asset")
	}
	return a, errs
}
