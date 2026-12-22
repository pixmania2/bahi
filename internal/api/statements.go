package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
)

// Page sizes and cursor length from the contract (getStatement).
const (
	defaultStatementLimit = 100
	maxStatementLimit     = 500
	maxCursorLen          = 512
)

// statementResponse is the contract's Statement.
type statementResponse struct {
	AccountID           uuid.UUID               `json:"account_id"`
	Asset               string                  `json:"asset"`
	From                string                  `json:"from"`
	To                  string                  `json:"to"`
	OpeningBalanceMinor decode.Amount           `json:"opening_balance_minor"`
	Lines               []statementLineResponse `json:"lines"`
	NextCursor          *string                 `json:"next_cursor"`
}

// statementLineResponse is the contract's StatementLine.
type statementLineResponse struct {
	EntryID             uuid.UUID     `json:"entry_id"`
	LineNo              int           `json:"line_no"`
	EffectiveDate       string        `json:"effective_date"`
	Description         *string       `json:"description"`
	Direction           string        `json:"direction"`
	AmountMinor         decode.Amount `json:"amount_minor"`
	RunningBalanceMinor decode.Amount `json:"running_balance_minor"`
}

// getStatement handles GET /v1/accounts/{account_id}/statement.
func (h *handlers) getStatement(w http.ResponseWriter, r *http.Request) {
	q, errs := queryParams(r, "from", "to", "limit", "cursor")
	account, _ := parseUUID(chi.URLParam(r, "account_id")) // getByID answers 404 if this fails
	in := statementInput(account, q, &errs)
	if errs.rejectQuery(w, r) {
		return
	}
	getByID(h, w, r, "account_id", func(ctx context.Context, tenant, _ uuid.UUID) (statementResponse, error) {
		s, err := h.store.Statement(ctx, tenant, in)
		if err != nil {
			return statementResponse{}, err
		}
		return toStatementResponse(in, s)
	})
}

// statementInput checks the query and converts it.
func statementInput(account uuid.UUID, q url.Values, errs *fieldErrors) store.StatementInput {
	in := store.StatementInput{
		Account: account, From: queryDate(q, "from", errs), To: queryDate(q, "to", errs), Limit: defaultStatementLimit,
	}
	// YYYY-MM-DD dates sort the same as text and as dates.
	if !in.From.IsZero() && !in.To.IsZero() && in.From.String() > in.To.String() {
		errs.add("query:to", "must not be before from")
	}
	if q.Has("limit") {
		n, err := strconv.Atoi(q.Get("limit"))
		if err != nil || n < 1 || n > maxStatementLimit {
			errs.add("query:limit", "must be a whole number from 1 to "+strconv.Itoa(maxStatementLimit))
		}
		in.Limit = n
	}
	// Without valid dates there is nothing to compare the cursor with.
	if q.Has("cursor") && !in.From.IsZero() && !in.To.IsZero() {
		after, ok := parseCursor(q.Get("cursor"), in)
		if !ok {
			errs.add("query:cursor", "must be the next_cursor of the same account with the same from and to")
		}
		in.After = &after
	}
	return in
}

func toStatementResponse(in store.StatementInput, s store.Statement) (statementResponse, error) {
	out := statementResponse{
		AccountID: in.Account, Asset: s.Asset, From: in.From.String(), To: in.To.String(),
		OpeningBalanceMinor: decode.Amount(s.Opening),
		Lines:               make([]statementLineResponse, len(s.Lines)),
	}
	for i, l := range s.Lines {
		out.Lines[i] = statementLineResponse{
			EntryID: l.EntryID, LineNo: l.LineNo, EffectiveDate: l.Date.String(),
			Direction: directionName(l.Direction), AmountMinor: decode.Amount(l.AmountMinor),
			RunningBalanceMinor: decode.Amount(l.Running),
		}
		if l.Description != "" {
			out.Lines[i].Description = &l.Description
		}
	}
	if s.Next != nil {
		cursor, err := formatCursor(in, *s.Next)
		if err != nil {
			return statementResponse{}, err
		}
		out.NextCursor = &cursor
	}
	return out, nil
}

// statementCursor is what next_cursor holds, as base64url of JSON. Clients
// must treat it as opaque.
//
// It is not signed. A client that forges one only gets wrong balances in its
// own answer: the tenant and the account that are read never come from the
// cursor, so it cannot reach a line that the client could not read anyway.
// Account, From and To are there to catch the honest mistake of changing one
// of them between pages, which would otherwise give wrong running balances
// without any error.
type statementCursor struct {
	Account string        `json:"a"`
	From    string        `json:"f"`
	To      string        `json:"t"`
	Date    string        `json:"d"`
	EntryID string        `json:"e"`
	LineNo  int           `json:"n"`
	Running decode.Amount `json:"r"`
	Opening decode.Amount `json:"o"`
}

func formatCursor(in store.StatementInput, p store.StatementPosition) (string, error) {
	raw, err := json.Marshal(statementCursor{
		Account: in.Account.String(), From: in.From.String(), To: in.To.String(),
		Date: p.Date.String(), EntryID: p.EntryID.String(), LineNo: p.LineNo,
		Running: decode.Amount(p.Running), Opening: decode.Amount(p.Opening),
	})
	return base64.RawURLEncoding.EncodeToString(raw), err
}

// parseCursor is the reverse of formatCursor. ok is false for anything
// formatCursor would not have returned for the statement in describes.
func parseCursor(s string, in store.StatementInput) (p store.StatementPosition, ok bool) {
	if len(s) > maxCursorLen {
		return p, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return p, false
	}
	var c statementCursor
	if decode.Decode(bytes.NewReader(raw), &c) != nil {
		return p, false
	}
	date, err := ledger.ParseDate(c.Date)
	id, idOK := parseUUID(c.EntryID)
	if err != nil || !idOK || c.LineNo < 1 || c.LineNo > math.MaxInt32 ||
		c.Account != in.Account.String() || c.From != in.From.String() || c.To != in.To.String() ||
		c.Date < c.From || c.Date > c.To {
		return p, false
	}
	return store.StatementPosition{
		Date: date, EntryID: id, LineNo: c.LineNo, Running: int64(c.Running), Opening: int64(c.Opening),
	}, true
}
