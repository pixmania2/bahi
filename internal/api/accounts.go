package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
)

// maxAccountsPerRequest is the batch cap (design Q14, provisional).
const maxAccountsPerRequest = 1000

// newAccount is the contract's NewAccount.
type newAccount struct {
	Code  string   `json:"code"`
	Name  string   `json:"name"`
	Type  string   `json:"type"`
	Asset string   `json:"asset"`
	Flags []string `json:"flags"`
}

// createAccountsRequest is the contract's CreateAccountsRequest. After validate
// it is also the canonical request that the idempotency hash covers.
type createAccountsRequest struct {
	LedgerID string       `json:"ledger_id"`
	Accounts []newAccount `json:"accounts"`
}

// accountResponse is the contract's Account.
type accountResponse struct {
	ID        uuid.UUID `json:"id"`
	LedgerID  uuid.UUID `json:"ledger_id"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Asset     string    `json:"asset"`
	Flags     []string  `json:"flags"`
	Closed    bool      `json:"closed"`
	CreatedAt time.Time `json:"created_at"`
}

// createAccountsResponse is the contract's CreateAccountsResponse.
type createAccountsResponse struct {
	Accounts []accountResponse `json:"accounts"`
}

func toAccountResponse(a store.Account) accountResponse {
	return accountResponse{
		ID: a.ID, LedgerID: a.LedgerID, Code: a.Code, Name: a.Name, Type: a.Type, Asset: a.AssetCode,
		Flags: ledger.Flags(a.Flags).Names(), Closed: a.Closed, CreatedAt: a.CreatedAt.UTC(),
	}
}

// toAccountResponses never returns nil, so no accounts encodes as [].
func toAccountResponses(accounts []store.Account) []accountResponse {
	out := make([]accountResponse, len(accounts))
	for i, a := range accounts {
		out[i] = toAccountResponse(a)
	}
	return out
}

// createAccounts handles POST /v1/accounts: all accounts or none.
//
// Checks run in the order of the W2-05 spec, E8: the shape of the body, the
// idempotency key, the ledger (404), the assets (400), the codes (409).
func (h *handlers) createAccounts(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req createAccountsRequest
	if !decode.Body(w, r, &req) {
		return
	}
	ledgerID, specs, errs := req.validate()
	if errs.reject(w, r) {
		return
	}

	idem, err := idempotency(r, tenant, req)
	if err != nil {
		h.internal(w, r, "create accounts", err)
		return
	}
	resp, err := h.store.CreateAccounts(r.Context(), idem, ledgerID, specs, creationRenderer(r.Context(), func(accounts []store.Account) any {
		return createAccountsResponse{Accounts: toAccountResponses(accounts)}
	}))
	var unknown *store.UnknownAssetsError
	if errors.As(err, &unknown) {
		for i, s := range specs {
			if slices.Contains(unknown.Codes, s.Asset) {
				errs.add(accountPointer(i, "asset"), "is not registered for this tenant")
			}
		}
		errs.reject(w, r)
		return
	}
	h.writeOutcome(w, r, "create accounts", resp, err)
}

// validate checks everything that needs no database, converts the request to
// domain types, and rewrites the ledger id and the flags in req to their
// canonical form. The order of the accounts stays: the response follows it.
func (req *createAccountsRequest) validate() (uuid.UUID, []ledger.AccountSpec, fieldErrors) {
	var errs fieldErrors
	ledgerID, ok := parseUUID(req.LedgerID)
	if !ok {
		errs.add("/ledger_id", "must be a UUID")
	}
	req.LedgerID = ledgerID.String()
	switch n := len(req.Accounts); {
	case n == 0:
		errs.add("/accounts", "must have at least 1 item")
	case n > maxAccountsPerRequest:
		errs.add("/accounts", "must have at most "+strconv.Itoa(maxAccountsPerRequest)+" items")
		return ledgerID, nil, errs // don't also list what is wrong inside
	}

	specs := make([]ledger.AccountSpec, len(req.Accounts))
	seen := make(map[string]bool, len(req.Accounts))
	for i, a := range req.Accounts {
		spec := ledger.AccountSpec{Code: a.Code, Name: a.Name, Type: ledger.AccountType(a.Type), Asset: a.Asset}
		for j, name := range a.Flags {
			flag, ok := ledger.ParseFlag(name)
			switch {
			case !ok:
				errs.add(accountPointer(i, "flags/"+strconv.Itoa(j)), "is not a known account flag")
			case spec.Flags&flag != 0:
				errs.add(accountPointer(i, "flags/"+strconv.Itoa(j)), "is listed twice")
			}
			spec.Flags |= flag
		}
		for _, p := range spec.Check() {
			errs.add(accountPointer(i, p.Field), p.Reason)
		}
		if a.Code != "" && seen[a.Code] {
			errs.add(accountPointer(i, "code"), "appears more than once in this request")
		}
		seen[a.Code] = true
		req.Accounts[i].Flags = spec.Flags.Names() // [] if there are none
		specs[i] = spec
	}
	return ledgerID, specs, errs
}

// accountPointer is the JSON Pointer to a field of accounts[i].
func accountPointer(i int, field string) string {
	return "/accounts/" + strconv.Itoa(i) + "/" + field
}

// duplicateCodesDetail names the codes already in use, up to ten of them.
func duplicateCodesDetail(codes []string) string {
	const maxListed = 10
	more := ""
	if n := len(codes) - maxListed; n > 0 {
		codes, more = codes[:maxListed], " and "+strconv.Itoa(n)+" more"
	}
	return "Already used in this ledger: " + strings.Join(codes, ", ") + more + "."
}

// getAccount handles GET /v1/accounts/{account_id}.
func (h *handlers) getAccount(w http.ResponseWriter, r *http.Request) {
	getByID(h, w, r, "account_id", func(ctx context.Context, tenant, id uuid.UUID) (accountResponse, error) {
		a, err := h.store.Account(ctx, tenant, id)
		return toAccountResponse(a), err
	})
}
