package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/money"
	"github.com/pixmania2/bahi/internal/store/db"
)

// ErrDuplicateLedgerName: the tenant already has a ledger of this name.
var ErrDuplicateLedgerName = errors.New("store: ledger name already used")

// DuplicateAssetError: the tenant already registered this asset code.
type DuplicateAssetError struct{ Code string }

func (e *DuplicateAssetError) Error() string {
	return "store: asset code already registered: " + e.Code
}

// DuplicateAccountCodesError lists the requested account codes that the
// ledger already uses, in request order.
type DuplicateAccountCodesError struct{ Codes []string }

func (e *DuplicateAccountCodesError) Error() string {
	return "store: account codes already used: " + strings.Join(e.Codes, ", ")
}

// UnknownAssetsError lists the requested asset codes that the tenant has
// not registered, sorted.
type UnknownAssetsError struct{ Codes []string }

func (e *UnknownAssetsError) Error() string {
	return "store: assets not registered: " + strings.Join(e.Codes, ", ")
}

// AssetMismatchError: a template needs Want, but the tenant registered the
// same code with another kind or scale. Assets are immutable, so the
// template can never be applied for this tenant.
type AssetMismatchError struct{ Want money.Asset }

func (e *AssetMismatchError) Error() string {
	return fmt.Sprintf("store: asset %s is registered, but not as a %s of scale %d",
		e.Want.Code, e.Want.Kind, e.Want.Scale)
}

// Ledger is a ledger with its close watermark.
type Ledger struct {
	db.Ledger
	ClosedThrough ledger.Date // zero if the ledger was never closed
}

// Account is an account with its closed state.
type Account struct {
	db.Account
	Closed bool
}

// NewLedger is a ledger that was just created, with its template's accounts.
type NewLedger struct {
	db.Ledger
	Accounts []Account
}

// Renderer is EntryRenderer for the creation of a T.
type Renderer[T any] struct {
	Created func(T) (Response, error)
	Failure Failure
}

// create runs insert under the idempotency protocol (mutate). The response is
// stored without an entry id, because no entry was created.
//
// It is a function and not a method because Go methods cannot have type
// parameters of their own.
func create[T any](ctx context.Context, s *Store, m Idempotency, render Renderer[T],
	insert func(ctx context.Context, q *db.Queries) (T, error),
) (Response, error) {
	return s.mutate(ctx, m, render.Failure, func(ctx context.Context, tx pgx.Tx) (Response, uuid.UUID, error) {
		created, err := insert(ctx, db.New(tx))
		if err != nil {
			return Response{}, uuid.Nil, err
		}
		resp, err := render.Created(created)
		return resp, uuid.Nil, err
	})
}

// CreateAsset registers an asset for the tenant. The business failure is
// *DuplicateAssetError. Errors are those of PostEntry.
func (s *Store) CreateAsset(ctx context.Context, m Idempotency, a money.Asset, render Renderer[db.Asset]) (Response, error) {
	return create(ctx, s, m, render, func(ctx context.Context, q *db.Queries) (db.Asset, error) {
		out, err := q.InsertAsset(ctx, db.InsertAssetParams{
			Code: a.Code, Kind: string(a.Kind), Scale: int16(a.Scale),
		})
		if violatesUnique(err, "assets_pkey") {
			return db.Asset{}, &DuplicateAssetError{Code: a.Code}
		}
		return out, wrap("insert asset", err)
	})
}

// CreateLedger creates a ledger and, if tmpl is not nil, applies the chart
// template. Everything happens in one transaction, in this order:
//
//  1. Insert the ledger. A taken name stops here (ErrDuplicateLedgerName,
//     the business failure).
//  2. Register each asset the template needs, unless the tenant has it,
//     then check that what is registered is what the template expects.
//  3. Insert the template's accounts with their balance rows.
//
// The accounts are in template order. Errors are those of PostEntry, and
// *AssetMismatchError, which is not stored under the idempotency key.
func (s *Store) CreateLedger(ctx context.Context, m Idempotency, name string, tmpl *ledger.Template, render Renderer[NewLedger]) (Response, error) {
	return create(ctx, s, m, render, func(ctx context.Context, q *db.Queries) (NewLedger, error) {
		id, err := uuid.NewV7()
		if err != nil {
			return NewLedger{}, fmt.Errorf("store: new ledger id: %w", err)
		}
		led, err := q.InsertLedger(ctx, db.InsertLedgerParams{ID: id, Name: name})
		if violatesUnique(err, "ledgers_tenant_id_name_key") {
			return NewLedger{}, ErrDuplicateLedgerName
		}
		if err != nil {
			return NewLedger{}, wrap("insert ledger", err)
		}
		if tmpl == nil {
			return NewLedger{Ledger: led}, nil
		}
		for _, a := range tmpl.Assets() {
			if err := ensureAsset(ctx, q, a); err != nil {
				return NewLedger{}, err
			}
		}
		accounts, err := insertAccounts(ctx, q, led.ID, tmpl.Accounts)
		return NewLedger{Ledger: led, Accounts: accounts}, err
	})
}

// CreateAccounts creates every account in specs in one ledger, or none.
// The specs must be well-formed (ledger.AccountSpec.Check) and their codes
// distinct. The accounts are in the order of specs.
//
// The business failure is *DuplicateAccountCodesError. Errors are those of
// PostEntry, and two that are not stored under the idempotency key:
// ErrNotFound if the ledger does not exist or belongs to another tenant
// (row-level security makes the two look the same), and *UnknownAssetsError.
func (s *Store) CreateAccounts(ctx context.Context, m Idempotency, ledgerID uuid.UUID, specs []ledger.AccountSpec, render Renderer[[]Account]) (Response, error) {
	return create(ctx, s, m, render, func(ctx context.Context, q *db.Queries) ([]Account, error) {
		if _, err := q.GetLedger(ctx, ledgerID); err != nil {
			return nil, notFoundOr("get ledger", err)
		}
		if err := checkAssetsRegistered(ctx, q, specs); err != nil {
			return nil, err
		}
		return insertAccounts(ctx, q, ledgerID, specs)
	})
}

// Ledger returns one of the tenant's ledgers, or ErrNotFound.
func (s *Store) Ledger(ctx context.Context, tenant, id uuid.UUID) (Ledger, error) {
	var out Ledger
	err := s.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
		row, err := db.New(tx).GetLedgerWithClose(ctx, id)
		if err != nil {
			return notFoundOr("get ledger", err)
		}
		closedThrough, err := optionalDate(row.ClosedThrough)
		out = Ledger{Ledger: row.Ledger, ClosedThrough: closedThrough}
		return err
	})
	return out, err
}

// Account returns one of the tenant's accounts, or ErrNotFound.
func (s *Store) Account(ctx context.Context, tenant, id uuid.UUID) (Account, error) {
	var out Account
	err := s.InTenantTx(ctx, tenant, func(tx pgx.Tx) error {
		row, err := db.New(tx).GetAccountWithClosed(ctx, id)
		out = Account{Account: row.Account, Closed: row.Closed}
		return notFoundOr("get account", err)
	})
	return out, err
}

// ensureAsset registers a if the tenant does not have its code yet, and
// checks that the registered asset has a's kind and scale.
func ensureAsset(ctx context.Context, q *db.Queries, a money.Asset) error {
	err := q.InsertAssetIfAbsent(ctx, db.InsertAssetIfAbsentParams{
		Code: a.Code, Kind: string(a.Kind), Scale: int16(a.Scale),
	})
	if err != nil {
		return wrap("insert asset if absent", err)
	}
	got, err := q.GetAsset(ctx, a.Code)
	if err != nil {
		return wrap("get asset", err)
	}
	if got.Kind != string(a.Kind) || got.Scale != int16(a.Scale) {
		return &AssetMismatchError{Want: a}
	}
	return nil
}

// checkAssetsRegistered returns *UnknownAssetsError unless the tenant has
// registered every asset in specs. The foreign key on accounts would catch
// it too, but could not name every missing code.
func checkAssetsRegistered(ctx context.Context, q *db.Queries, specs []ledger.AccountSpec) error {
	codes := make([]string, len(specs))
	for i, s := range specs {
		codes[i] = s.Asset
	}
	slices.Sort(codes)
	codes = slices.Compact(codes) // drops adjacent duplicates, hence the sort

	registered, err := q.RegisteredAssetCodes(ctx, codes)
	if err != nil {
		return wrap("registered asset codes", err)
	}
	unknown := slices.DeleteFunc(codes, func(c string) bool { return slices.Contains(registered, c) })
	if len(unknown) > 0 {
		return &UnknownAssetsError{Codes: unknown}
	}
	return nil
}

// insertAccounts inserts specs and their balance rows with one statement.
// The statement skips codes that are already used and returns only the rows
// it inserted, so a spec without a row is a duplicate; returning the error
// rolls the whole transaction back.
func insertAccounts(ctx context.Context, q *db.Queries, ledgerID uuid.UUID, specs []ledger.AccountSpec) ([]Account, error) {
	p := db.InsertAccountsParams{LedgerID: ledgerID}
	for _, s := range specs {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("store: new account id: %w", err)
		}
		p.Ids = append(p.Ids, id)
		p.Codes = append(p.Codes, s.Code)
		p.Names = append(p.Names, s.Name)
		p.AssetCodes = append(p.AssetCodes, s.Asset)
		p.Types = append(p.Types, string(s.Type))
		p.Flags = append(p.Flags, int32(s.Flags))
	}
	rows, err := q.InsertAccounts(ctx, p)
	if err != nil {
		return nil, wrap("insert accounts", err)
	}

	// The rows come back in no promised order; put them in spec order.
	byCode := make(map[string]db.InsertAccountsRow, len(rows))
	for _, r := range rows {
		byCode[r.Code] = r
	}
	out := make([]Account, 0, len(specs))
	var taken []string
	for _, s := range specs {
		r, ok := byCode[s.Code]
		if !ok {
			taken = append(taken, s.Code)
			continue
		}
		// A new account's balance row starts with closed = false.
		out = append(out, Account{Account: db.Account(r)})
	}
	if len(taken) > 0 {
		return nil, &DuplicateAccountCodesError{Codes: taken}
	}
	return out, nil
}

// violatesUnique reports whether err is a violation of the named unique
// constraint. Naming it matters: a primary-key collision on a generated id
// is an internal error, not a duplicate the caller can fix.
func violatesUnique(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}

// notFoundOr turns "no rows" into ErrNotFound and wraps any other error.
func notFoundOr(op string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return wrap(op, err)
}

// wrap adds the operation to err, and keeps nil as nil.
func wrap(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("store: %s: %w", op, err)
}
