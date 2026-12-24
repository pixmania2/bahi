package api

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/api/decode"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/api/reqinfo"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/money"
	"github.com/pixmania2/bahi/internal/store"
)

// Limits from the contract (CreateEntryRequest, ExternalRef).
const (
	maxDescriptionLen = 500
	maxExternalIDLen  = 255
)

// externalSystem is the contract's pattern for ExternalRef.system.
var externalSystem = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// createEntryRequest is the contract's CreateEntryRequest. After validate it
// is also the canonical request that the idempotency hash covers, so adding,
// renaming or reordering members changes the hash of every request.
type createEntryRequest struct {
	LedgerID      string       `json:"ledger_id"`
	Mode          string       `json:"mode"`
	EffectiveDate string       `json:"effective_date"`
	Description   string       `json:"description"`
	ExternalRef   *externalRef `json:"external_ref"`
	Lines         []entryLine  `json:"lines"`
}

// externalRef is the contract's ExternalRef.
type externalRef struct {
	System string `json:"system"`
	ID     string `json:"id"`
}

// entryLine is the contract's EntryLineInput. The account members are
// pointers so that an absent one and an empty one differ.
type entryLine struct {
	AccountID   *string       `json:"account_id"`
	AccountCode *string       `json:"account_code"`
	Direction   string        `json:"direction"`
	AmountMinor decode.Amount `json:"amount_minor"`
}

// entryResponse is the contract's Entry. Pointers are the members that may
// be null.
type entryResponse struct {
	ID              string              `json:"id"`
	LedgerID        string              `json:"ledger_id"`
	Kind            string              `json:"kind"`
	Status          string              `json:"status"`
	EffectiveDate   string              `json:"effective_date"`
	Description     *string             `json:"description"`
	ExternalRef     *externalRef        `json:"external_ref"`
	Lines           []entryLineResponse `json:"lines"`
	ReversesEntryID *string             `json:"reverses_entry_id"`
	ReversedBy      *string             `json:"reversed_by"`
	ResolvesEntryID *string             `json:"resolves_entry_id"`
	ResolvedBy      *string             `json:"resolved_by"`
	ContentHash     string              `json:"content_hash"`
	CreatedAt       time.Time           `json:"created_at"`
}

// entryLineResponse is the contract's EntryLine.
type entryLineResponse struct {
	LineNo      int           `json:"line_no"`
	AccountID   string        `json:"account_id"`
	AccountCode string        `json:"account_code"`
	Asset       string        `json:"asset"`
	Direction   string        `json:"direction"`
	AmountMinor decode.Amount `json:"amount_minor"`
	Book        string        `json:"book"`
}

// directions maps the contract's names to the ledger's.
var directions = map[string]ledger.Direction{"debit": ledger.Debit, "credit": ledger.Credit}

// directionName is the reverse of directions.
func directionName(d ledger.Direction) string {
	if d == ledger.Credit {
		return "credit"
	}
	return "debit"
}

// createEntry handles POST /v1/entries.
//
// Everything that can be checked without the database is checked before the
// idempotency key is touched, so a 400 never uses up a key.
func (h *handlers) createEntry(w http.ResponseWriter, r *http.Request) {
	tenant, ok := h.tenant(w, r)
	if !ok {
		return
	}
	var req createEntryRequest
	if !decode.Body(w, r, &req) {
		return
	}
	in, errs := req.validate()
	if errs.reject(w, r) {
		return
	}
	idem, err := idempotency(r, tenant, req)
	if err != nil {
		h.internal(w, r, "post entry", err)
		return
	}

	ctx := r.Context()
	post := store.PostInput{Entry: in}
	post.CreatedBy, post.Traceparent = origin(ctx)
	post.MaySystem = maySystem(ctx)
	resp, err := h.store.PostEntry(ctx, idem, post, entryRenderer(ctx))
	h.writeOutcome(w, r, "post entry", resp, err)
}

// origin returns who sent the request and its traceparent, "" if it had none.
func origin(ctx context.Context) (subject, traceparent string) {
	if p, ok := auth.FromContext(ctx); ok {
		subject = p.Subject
	}
	if info := reqinfo.From(ctx); info != nil {
		traceparent = info.Traceparent
	}
	return subject, traceparent
}

// maySystem reports whether the sender may move SYSTEM_ONLY accounts (spec
// M2-13). Without a principal the answer is no.
func maySystem(ctx context.Context) bool {
	p, _ := auth.FromContext(ctx)
	return p.HasScope(auth.ScopeLedgerSystem)
}

// entryRenderer renders the outcome of a mutation that creates an entry.
func entryRenderer(ctx context.Context) store.EntryRenderer {
	return store.EntryRenderer{
		Created: func(e store.Entry) (store.Response, error) {
			return jsonResponse(http.StatusCreated, toEntryResponse(e))
		},
		Failure: func(err error) (store.Response, bool) { return businessFailure(ctx, err) },
	}
}

// getEntry handles GET /v1/entries/{entry_id}.
func (h *handlers) getEntry(w http.ResponseWriter, r *http.Request) {
	getByID(h, w, r, "entry_id", func(ctx context.Context, tenant, id uuid.UUID) (entryResponse, error) {
		e, err := h.store.Entry(ctx, tenant, id)
		return toEntryResponse(e), err
	})
}

// validate checks everything that needs no database, converts the request to
// the ledger's input, and rewrites the ids in req to their canonical lower
// case. The number of lines is left to the ledger, whose answer is
// invalid-entry (spec W2-05, V1).
func (req *createEntryRequest) validate() (ledger.EntryInput, fieldErrors) {
	var errs fieldErrors
	in := ledger.EntryInput{Kind: ledger.Kind(req.Mode), Description: req.Description}

	if id, ok := parseUUID(req.LedgerID); ok {
		in.LedgerID, req.LedgerID = ledger.LedgerID(id), id.String()
	} else {
		errs.add("/ledger_id", "must be a UUID")
	}
	if in.Kind != ledger.KindPost && in.Kind != ledger.KindPending {
		errs.add("/mode", "must be post or pending")
	}
	in.EffectiveDate = bodyDate("/effective_date", req.EffectiveDate, &errs)
	checkDescription(req.Description, &errs)
	if ref := req.ExternalRef; ref != nil {
		if !externalSystem.MatchString(ref.System) {
			errs.add("/external_ref/system", "must be 1 to 64 characters from a-z, 0-9, '.', '_' and '-', starting with a letter or digit")
		}
		if ref.ID == "" {
			errs.add("/external_ref/id", "is required")
		} else if reason := checkText(ref.ID, maxExternalIDLen); reason != "" {
			errs.add("/external_ref/id", reason)
		}
		in.ExternalRef = ledger.ExternalRef{System: ref.System, ID: ref.ID}
	}
	if req.Lines == nil {
		errs.add("/lines", "is required")
	}
	in.Lines = make([]ledger.LineInput, len(req.Lines))
	for i := range req.Lines {
		in.Lines[i] = req.Lines[i].validate("/lines/"+strconv.Itoa(i), &errs)
	}
	return in, errs
}

// bodyDate reads the required date member that pointer names.
func bodyDate(pointer, s string, errs *fieldErrors) ledger.Date {
	date, err := ledger.ParseDate(s)
	if err != nil {
		errs.add(pointer, "must be a calendar date in the form YYYY-MM-DD")
	}
	return date
}

func checkDescription(s string, errs *fieldErrors) {
	if reason := checkText(s, maxDescriptionLen); reason != "" {
		errs.add("/description", reason)
	}
}

func (l *entryLine) validate(pointer string, errs *fieldErrors) ledger.LineInput {
	in := ledger.LineInput{Direction: directions[l.Direction], AmountMinor: int64(l.AmountMinor)}
	switch {
	case (l.AccountID == nil) == (l.AccountCode == nil):
		errs.add(pointer, "must have exactly one of account_id and account_code")
	case l.AccountID != nil:
		id, ok := parseUUID(*l.AccountID)
		if !ok || id == uuid.Nil { // the ledger reads the zero id as "no id"
			errs.add(pointer+"/account_id", "must be the UUID of an account")
		}
		canonical := id.String()
		in.AccountID, l.AccountID = ledger.AccountID(id), &canonical
	default:
		if !ledger.ValidAccountCode(*l.AccountCode) {
			errs.add(pointer+"/account_code", "must be 1 to 64 characters from A-Z, a-z, 0-9, ':', '_' and '-'")
		}
		in.AccountCode = *l.AccountCode
	}
	if in.Direction == "" {
		errs.add(pointer+"/direction", "must be debit or credit")
	}
	if money.ValidateLineAmount(in.AmountMinor) != nil {
		errs.add(pointer+"/amount_minor", "must be greater than zero")
	}
	return in
}

// checkText returns why s cannot be stored as free text of at most maxLen
// characters, or "". PostgreSQL cannot store NUL.
func checkText(s string, maxLen int) string {
	switch {
	case utf8.RuneCountInString(s) > maxLen:
		return "must be at most " + strconv.Itoa(maxLen) + " characters"
	case strings.ContainsRune(s, 0):
		return "must not contain the NUL character"
	}
	return ""
}

// businessFailure returns the 409 or 422 response for err, which is stored
// and replayed (ADR-0003). ok is false for any other error.
func businessFailure(ctx context.Context, err error) (resp store.Response, ok bool) {
	p, detail, ext, ok := businessProblem(err)
	if !ok {
		return store.Response{}, false
	}
	resp, encodeErr := jsonResponse(p.Status, problem.Body(ctx, p, detail, ext))
	return resp, encodeErr == nil
}

// businessProblem maps a business error to its row of design §7.3.
func businessProblem(err error) (p problem.Problem, detail string, ext map[string]any, ok bool) {
	var (
		invalid    ledger.ErrInvalidEntry
		unknown    ledger.ErrUnknownAccount
		unbalanced ledger.ErrUnbalanced
		limit      ledger.ErrLimitExceeded
		closed     ledger.ErrAccountClosed
		period     *store.PeriodClosedError
		duplicate  *store.DuplicateExternalRefError
		notPending ledger.ErrNotPending
		resolved   ledger.ErrAlreadyResolved
		notRev     ledger.ErrNotReversible
		reversed   ledger.ErrAlreadyReversed
		notForward *store.CloseNotForwardError
		inFuture   *store.CloseInFutureError
		asset      *store.DuplicateAssetError
		codes      *store.DuplicateAccountCodesError
	)
	switch {
	case errors.As(err, &invalid):
		return problem.InvalidEntry, "The entry is not valid: " + invalid.Reason + ".", nil, true
	case errors.As(err, &unknown):
		return problem.UnknownAccount, "Line " + strconv.Itoa(unknown.Line) + " names an account that is not in this ledger.",
			map[string]any{"line_no": unknown.Line}, true
	case errors.As(err, &unbalanced):
		return problem.UnbalancedEntry, "Debits and credits in " + unbalanced.Asset + " are not equal.", map[string]any{
			"asset":         unbalanced.Asset,
			"debits_minor":  money.FormatMinor(unbalanced.Debits),
			"credits_minor": money.FormatMinor(unbalanced.Credits),
		}, true
	case errors.As(err, &limit):
		return problem.LimitExceeded, "The entry would take an account past its limit.",
			map[string]any{"account_id": limit.Account.String(), "line_no": limit.Line}, true
	case errors.Is(err, store.ErrLimitConstraint):
		// The database does not say which account, so the members are left out.
		return problem.LimitExceeded, "The entry would take an account past its limit.", nil, true
	case errors.As(err, &closed):
		return problem.AccountClosed, "", map[string]any{"account_id": closed.Account.String()}, true
	case errors.As(err, &period):
		return problem.PeriodClosed, "The ledger is closed through " + period.ClosedThrough.String() + ".",
			map[string]any{"closed_through": period.ClosedThrough.String()}, true
	case errors.As(err, &duplicate):
		return problem.DuplicateExternalRef, "An entry with this external reference already exists.",
			map[string]any{"entry_id": duplicate.EntryID.String()}, true
	case errors.As(err, &notPending):
		return problem.NotPending, "Only an entry of kind pending can be committed or voided.", nil, true
	case errors.As(err, &resolved):
		return problem.AlreadyResolved, "The pending entry was already committed or voided.",
			map[string]any{"resolved_by": resolved.ResolvedBy.String()}, true
	case errors.As(err, &notRev):
		return problem.NotReversible, "Only a posted entry that is not itself a reversal can be reversed.", nil, true
	case errors.As(err, &reversed):
		return problem.AlreadyReversed, "The entry was already reversed.",
			map[string]any{"reversed_by": reversed.ReversedBy.String()}, true
	case errors.As(err, &notForward):
		return problem.CloseNotForward, "The ledger is already closed through " + notForward.ClosedThrough.String() +
				". A close must be for a later date.",
			map[string]any{"closed_through": notForward.ClosedThrough.String()}, true
	case errors.As(err, &inFuture):
		return problem.CloseInFuture, "A ledger can be closed through today (" + inFuture.Today.String() +
				" in Asia/Kolkata) at the latest.",
			map[string]any{"today": inFuture.Today.String()}, true
	case errors.As(err, &asset):
		return problem.DuplicateCode, "Asset code " + asset.Code + " is already registered.", nil, true
	case errors.Is(err, store.ErrDuplicateLedgerName):
		return problem.DuplicateCode, "A ledger with this name already exists.", nil, true
	case errors.As(err, &codes):
		return problem.DuplicateCode, duplicateCodesDetail(codes.Codes), nil, true
	}
	return problem.Problem{}, "", nil, false
}

func jsonResponse(status int, v any) (store.Response, error) {
	body, err := json.Marshal(v)
	return store.Response{Status: status, Body: body}, err
}

// entryStatus derives the contract's status from the entry's kind and from
// what later entries did to it.
func entryStatus(e store.Entry) string {
	switch {
	case e.Kind == ledger.KindVoid:
		return "void"
	case e.Kind == ledger.KindPending && e.ResolvedBy.IsZero():
		return "pending"
	case e.Kind == ledger.KindPending && e.ResolvedKind == ledger.KindCommit:
		return "committed"
	case e.Kind == ledger.KindPending:
		return "voided"
	case !e.ReversedBy.IsZero():
		return "reversed"
	}
	return "posted"
}

func toEntryResponse(e store.Entry) entryResponse {
	book := "posted"
	if e.Kind == ledger.KindPending {
		book = "pending"
	}
	out := entryResponse{
		ID: e.ID.String(), LedgerID: e.LedgerID.String(), Kind: string(e.Kind),
		Status:          entryStatus(e),
		EffectiveDate:   e.EffectiveDate.String(),
		Lines:           make([]entryLineResponse, len(e.Lines)),
		ReversesEntryID: optionalEntryID(e.Reverses), ReversedBy: optionalEntryID(e.ReversedBy),
		ResolvesEntryID: optionalEntryID(e.Resolves), ResolvedBy: optionalEntryID(e.ResolvedBy),
		ContentHash: hex.EncodeToString(e.ContentHash[:]), CreatedAt: e.CreatedAt,
	}
	if e.Description != "" {
		out.Description = &e.Description
	}
	if e.ExternalRef != (ledger.ExternalRef{}) {
		out.ExternalRef = &externalRef{System: e.ExternalRef.System, ID: e.ExternalRef.ID}
	}
	for i, l := range e.Lines {
		out.Lines[i] = entryLineResponse{
			LineNo: l.LineNo, AccountID: l.AccountID.String(), AccountCode: e.AccountCodes[l.AccountID],
			Asset: l.Asset, Direction: directionName(l.Direction), AmountMinor: decode.Amount(l.AmountMinor), Book: book,
		}
	}
	return out
}

func optionalEntryID(id ledger.EntryID) *string {
	if id.IsZero() {
		return nil
	}
	s := id.String()
	return &s
}
