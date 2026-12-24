package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store/db"
)

// PeriodClosedError is period-closed: the entry is dated on or before the
// ledger's close watermark.
type PeriodClosedError struct{ ClosedThrough ledger.Date }

func (e *PeriodClosedError) Error() string {
	return "store: period is closed through " + e.ClosedThrough.String()
}

// DuplicateExternalRefError is duplicate-external-ref: EntryID already uses
// the external reference in this ledger.
type DuplicateExternalRefError struct{ EntryID uuid.UUID }

func (e *DuplicateExternalRefError) Error() string {
	return "store: external reference already used by entry " + e.EntryID.String()
}

// Entry is a stored entry with what its readers need besides the domain
// fields.
type Entry struct {
	ledger.Entry
	CreatedAt    time.Time
	AccountCodes map[ledger.AccountID]string // of every account in Lines
	// ResolvedKind is KindCommit or KindVoid if ResolvedBy is set, else "".
	ResolvedKind ledger.Kind

	// systemLine is the first line on a SYSTEM_ONLY account, or nil. Only
	// loadEntry sets it.
	systemLine *ledger.Line
}

// PostInput is a request to post an entry.
type PostInput struct {
	Entry       ledger.EntryInput // PostEntry sets the ID
	CreatedBy   string            // the principal's subject
	Traceparent string            // of the request; "" if it had none
	MaySystem   bool              // the principal may move SYSTEM_ONLY accounts
}

// EntryRenderer turns the outcome of an entry mutation into the response
// that is stored under the idempotency key. The API supplies it, because the
// response must be stored in the same transaction as the entry.
type EntryRenderer struct {
	Created func(Entry) (Response, error)
	Failure Failure
}

// PostEntry posts one entry (spec W3-01). Same key and same request give the
// same response, whether it was a success or a business failure.
//
// Errors: ErrKeyReused, ErrKeyInProgress, ErrLockTimeout, ledger.ErrSystemOnly
// (not stored under the key, spec M2-13), or an internal one.
// A business failure is not an error here but a Response with its status.
func (s *Store) PostEntry(ctx context.Context, m Idempotency, in PostInput, render EntryRenderer) (Response, error) {
	return s.mutate(ctx, m, render.Failure, func(ctx context.Context, tx pgx.Tx) (Response, uuid.UUID, error) {
		e, err := post(ctx, db.New(tx), s.strategy, m.Tenant, in)
		if err != nil {
			return Response{}, uuid.Nil, err
		}
		resp, err := render.Created(e)
		return resp, uuid.UUID(e.ID), err
	})
}

// post is steps P3 to P8. Their order is the design; the spec has a table of
// what breaks when it changes.
func post(ctx context.Context, q *db.Queries, st strategy, tenant uuid.UUID, in PostInput) (Entry, error) {
	ledgerID := uuid.UUID(in.Entry.LedgerID)

	// P3: the ledger lock first, then everything that depends on it.
	createdAt, err := enterLedger(ctx, q, st, ledgerID, in.Entry.EffectiveDate, in.Entry.ExternalRef)
	if err != nil {
		return Entry{}, err
	}

	// P4. An account that is not found is left out; NewEntry reports it.
	accounts, codes, err := resolveAccounts(ctx, q, in.Entry)
	if err != nil {
		return Entry{}, err
	}
	if !in.MaySystem {
		if err := checkSystemOnly(in.Entry.Lines, accounts, codes); err != nil {
			return Entry{}, err
		}
	}

	// P5.
	ids := make([]uuid.UUID, 0, len(accounts))
	for id := range accounts {
		ids = append(ids, uuid.UUID(id))
	}
	before, err := st.readBalances(ctx, q, ids)
	if err != nil {
		return Entry{}, err
	}

	// P6.
	id, err := uuid.NewV7()
	if err != nil {
		return Entry{}, fmt.Errorf("store: new entry id: %w", err)
	}
	in.Entry.ID = ledger.EntryID(id)
	entry, err := ledger.NewEntry(in.Entry, accounts)
	if err != nil {
		return Entry{}, err
	}
	after, err := ledger.Apply(entry.Kind, entry.Lines, before)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{Entry: entry, CreatedAt: createdAt, AccountCodes: codes}

	// P7, P8.
	return e, record(ctx, q, st, tenant, e, entry.Lines, before, after, in.CreatedBy, in.Traceparent)
}

// record is steps P7 and P8, the same for every kind of entry: store the
// entry and its lines, move the balances from before to after, and only then,
// while the balance rows are locked, write the event. moved are the lines
// that moved the balances: those of e itself, or for a void those of the
// pending entry.
func record(ctx context.Context, q *db.Queries, st strategy, tenant uuid.UUID, e Entry, moved []ledger.Line,
	before, after map[ledger.AccountID]ledger.Balance, createdBy, traceparent string,
) error {
	if err := storeEntry(ctx, q, e, createdBy); err != nil {
		return err
	}
	if err := st.moveBalances(ctx, q, before, after); err != nil {
		return err
	}
	return insertEntryEvent(ctx, q, tenant, e, moved, after, traceparent)
}

// enterLedger is step P3. It takes the ledger lock, refuses an external
// reference that is already used, refuses a date in a closed period, and
// returns the entry's creation time, read while the lock is held.
//
// The reference comes before the date and the limits so that a producer that
// sends an entry again always learns that it was already posted (owner
// decision, 2026-12-22).
//
// If the ledger does not exist there is no lock, reference or watermark. The
// caller goes on and finds no accounts either, so the answer is
// unknown-account.
func enterLedger(ctx context.Context, q *db.Queries, st strategy, id uuid.UUID, date ledger.Date, ref ledger.ExternalRef) (time.Time, error) {
	found, err := st.lockLedger(ctx, q, id)
	if err != nil {
		return time.Time{}, err
	}
	if found && ref != (ledger.ExternalRef{}) {
		existing, err := entryByRef(ctx, q, id, ref)
		if err == nil {
			return time.Time{}, &DuplicateExternalRefError{existing}
		}
		if !errors.Is(err, ErrNotFound) {
			return time.Time{}, err
		}
	}
	return checkOpen(ctx, q, id, date)
}

// checkOpen refuses a date on or before the ledger's close watermark and
// returns the wall clock. The caller must hold the ledger lock.
func checkOpen(ctx context.Context, q *db.Queries, ledgerID uuid.UUID, date ledger.Date) (time.Time, error) {
	state, err := q.CloseState(ctx, ledgerID)
	if err != nil {
		return time.Time{}, wrap("read close watermark", err)
	}
	if d := toDate(date); state.ClosedThrough.Valid && !d.Time.After(state.ClosedThrough.Time) {
		closedThrough, err := fromDate(state.ClosedThrough)
		if err != nil {
			return time.Time{}, err
		}
		return time.Time{}, &PeriodClosedError{closedThrough}
	}
	return state.ReadAt.UTC(), nil
}

func entryByRef(ctx context.Context, q *db.Queries, ledgerID uuid.UUID, ref ledger.ExternalRef) (uuid.UUID, error) {
	id, err := q.EntryIDByExternalRef(ctx, db.EntryIDByExternalRefParams{
		LedgerID: ledgerID, ExternalSystem: ref.System, ExternalID: ref.ID,
	})
	return id, notFoundOr("entry by external reference", err)
}

// resolveAccounts is step P4: the accounts of the entry's ledger that its
// lines name, and their codes.
func resolveAccounts(ctx context.Context, q *db.Queries, in ledger.EntryInput) (map[ledger.AccountID]ledger.Account, map[ledger.AccountID]string, error) {
	p := db.ResolveAccountsParams{LedgerID: uuid.UUID(in.LedgerID), Ids: []uuid.UUID{}, Codes: []string{}}
	for _, l := range in.Lines {
		if l.AccountCode != "" {
			p.Codes = append(p.Codes, l.AccountCode)
		} else {
			p.Ids = append(p.Ids, uuid.UUID(l.AccountID))
		}
	}
	rows, err := q.ResolveAccounts(ctx, p)
	if err != nil {
		return nil, nil, wrap("resolve accounts", err)
	}
	accounts := make(map[ledger.AccountID]ledger.Account, len(rows))
	codes := make(map[ledger.AccountID]string, len(rows))
	for _, r := range rows {
		id := ledger.AccountID(r.ID)
		codes[id] = r.Code
		accounts[id] = ledger.Account{
			ID: id, LedgerID: ledger.LedgerID(r.LedgerID), Code: r.Code, Asset: r.AssetCode,
			Type: ledger.AccountType(r.Type), Flags: ledger.Flags(r.Flags),
		}
	}
	return accounts, codes, nil
}

// checkSystemOnly refuses requested lines that name a SYSTEM_ONLY account (spec
// M2-13). It runs before any balance is locked, so a caller that is refused
// never makes others wait. A line whose account is unknown is left to NewEntry.
func checkSystemOnly(lines []ledger.LineInput, accounts map[ledger.AccountID]ledger.Account, codes map[ledger.AccountID]string) error {
	byCode := make(map[string]ledger.AccountID, len(codes))
	for id, code := range codes {
		byCode[code] = id
	}
	for i, l := range lines {
		id := l.AccountID
		if l.AccountCode != "" {
			id = byCode[l.AccountCode]
		}
		// An id that is not in the map gives the zero Account, without flags.
		if accounts[id].Flags&ledger.SystemOnly != 0 {
			return ledger.ErrSystemOnly{Account: id, Line: i + 1}
		}
	}
	return nil
}

// checkMayMove is checkSystemOnly for an existing entry whose lines are about
// to be committed, voided or reversed.
func (e Entry) checkMayMove(maySystem bool) error {
	if maySystem || e.systemLine == nil {
		return nil
	}
	return ledger.ErrSystemOnly{Account: e.systemLine.AccountID, Line: e.systemLine.LineNo}
}

// storeEntry writes the entry row and its lines (first half of P7).
func storeEntry(ctx context.Context, q *db.Queries, e Entry, createdBy string) error {
	n, err := q.InsertEntry(ctx, db.InsertEntryParams{
		ID:              uuid.UUID(e.ID),
		LedgerID:        uuid.UUID(e.LedgerID),
		Kind:            string(e.Kind),
		EffectiveDate:   toDate(e.EffectiveDate),
		Description:     optionalText(e.Description),
		ExternalSystem:  optionalText(e.ExternalRef.System),
		ExternalID:      optionalText(e.ExternalRef.ID),
		ReversesEntryID: optionalID(uuid.UUID(e.Reverses)),
		ResolvesEntryID: optionalID(uuid.UUID(e.Resolves)),
		ContentHash:     e.ContentHash[:],
		CreatedAt:       e.CreatedAt,
		CreatedBy:       createdBy,
	})
	if err != nil {
		return wrap("insert entry", err)
	}
	if n == 0 {
		return conflict(ctx, q, e)
	}
	if len(e.Lines) == 0 { // a void
		return nil
	}

	p := db.InsertEntryLinesParams{EntryID: uuid.UUID(e.ID), Book: "P", EffectiveDate: toDate(e.EffectiveDate)}
	if e.Kind == ledger.KindPending {
		p.Book = "N"
	}
	for _, l := range e.Lines {
		p.LineNos = append(p.LineNos, int32(l.LineNo)) // #nosec G115 -- at most ledger.MaxLines
		p.AccountIds = append(p.AccountIds, uuid.UUID(l.AccountID))
		p.AssetCodes = append(p.AssetCodes, l.Asset)
		p.Directions = append(p.Directions, string(l.Direction))
		p.AmountsMinor = append(p.AmountsMinor, l.AmountMinor)
	}
	_, err = q.InsertEntryLines(ctx, p)
	return wrap("insert entry lines", err)
}

// conflict explains why a unique index refused e. The entry in its way was
// committed after this transaction looked for it.
func conflict(ctx context.Context, q *db.Queries, e Entry) error {
	if !e.Resolves.IsZero() {
		if err := checkUnresolved(ctx, q, uuid.UUID(e.Resolves)); err != nil {
			return err
		}
	}
	if !e.Reverses.IsZero() {
		if err := checkUnreversed(ctx, q, uuid.UUID(e.Reverses)); err != nil {
			return err
		}
	}
	if e.ExternalRef != (ledger.ExternalRef{}) {
		existing, err := entryByRef(ctx, q, uuid.UUID(e.LedgerID), e.ExternalRef)
		if err == nil {
			return &DuplicateExternalRefError{existing}
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return fmt.Errorf("store: entry %s was refused by a unique index, but no conflicting entry was found", e.ID)
}

// Entry returns one of the tenant's entries, or ErrNotFound.
func (s *Store) Entry(ctx context.Context, tenant, id uuid.UUID) (Entry, error) {
	var out Entry
	err := s.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
		var err error
		out, err = loadEntry(ctx, db.New(tx), id)
		return err
	})
	return out, err
}

// loadEntry reads an entry, its lines and what became of it.
func loadEntry(ctx context.Context, q *db.Queries, id uuid.UUID) (Entry, error) {
	row, err := q.GetEntry(ctx, id)
	if err != nil {
		return Entry{}, notFoundOr("get entry", err)
	}
	lines, err := q.GetEntryLines(ctx, id)
	if err != nil {
		return Entry{}, wrap("get entry lines", err)
	}
	return toEntry(row, lines)
}

func toEntry(row db.GetEntryRow, lines []db.GetEntryLinesRow) (Entry, error) {
	r := row.Entry
	date, err := fromDate(r.EffectiveDate)
	if err != nil {
		return Entry{}, err
	}
	e := Entry{
		Entry: ledger.Entry{
			ID: ledger.EntryID(r.ID), LedgerID: ledger.LedgerID(r.LedgerID), Kind: ledger.Kind(r.Kind),
			EffectiveDate: date, Description: r.Description.String,
			ExternalRef: ledger.ExternalRef{System: r.ExternalSystem.String, ID: r.ExternalID.String},
			Reverses:    ledger.EntryID(r.ReversesEntryID.Bytes), // NULL gives the zero id
			Resolves:    ledger.EntryID(r.ResolvesEntryID.Bytes),
			ReversedBy:  ledger.EntryID(row.ReversedBy.Bytes),
			ResolvedBy:  ledger.EntryID(row.ResolvedBy.Bytes),
		},
		ResolvedKind: ledger.Kind(row.ResolvedKind.String),
		CreatedAt:    r.CreatedAt.UTC(),
		AccountCodes: make(map[ledger.AccountID]string),
	}
	copy(e.ContentHash[:], r.ContentHash)
	for _, l := range lines {
		id := ledger.AccountID(l.AccountID)
		e.AccountCodes[id] = l.AccountCode
		e.Lines = append(e.Lines, ledger.Line{
			LineNo: int(l.LineNo), AccountID: id, Asset: l.AssetCode,
			Direction: ledger.Direction(l.Direction), AmountMinor: l.AmountMinor,
		})
		if e.systemLine == nil && ledger.Flags(l.AccountFlags)&ledger.SystemOnly != 0 {
			line := e.Lines[len(e.Lines)-1]
			e.systemLine = &line
		}
	}
	return e, nil
}

// toDate converts a ledger date for PostgreSQL. A ledger.Date is always a
// real date or zero, so the parse cannot fail except for zero, which becomes
// NULL.
func toDate(d ledger.Date) pgtype.Date {
	t, err := time.Parse(time.DateOnly, d.String())
	return pgtype.Date{Time: t, Valid: err == nil}
}

func fromDate(d pgtype.Date) (ledger.Date, error) {
	return ledger.ParseDate(d.Time.Format(time.DateOnly))
}

// optionalDate is fromDate for a column that may be NULL, which becomes the
// zero Date.
func optionalDate(d pgtype.Date) (ledger.Date, error) {
	if !d.Valid {
		return ledger.Date{}, nil
	}
	return fromDate(d)
}
