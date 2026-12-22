package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/money"
	"github.com/pixmania2/bahi/internal/store/db"
)

// AccountBalance is an account's current balance.
type AccountBalance struct {
	AccountID uuid.UUID
	Asset     string
	ledger.Balance
	Posted    int64 // signed by account type
	Available int64 // Posted less the pending amounts that would reduce it
}

// DatedBalance is an account's posted balance as of a business date.
type DatedBalance struct {
	AccountID       uuid.UUID
	Asset           string
	Debits, Credits int64
	Posted          int64 // signed by account type
}

// StatementPosition is a place in a statement: the last line already
// returned and the balance after it.
type StatementPosition struct {
	Date    ledger.Date
	EntryID uuid.UUID
	LineNo  int
	Running int64
	Opening int64 // of the whole statement, so that it is added up only once
}

// StatementInput selects one page of a statement.
type StatementInput struct {
	Account  uuid.UUID
	From, To ledger.Date // both included
	Limit    int
	After    *StatementPosition // nil for the first page
}

// StatementLine is one posted line with the balance after it.
type StatementLine struct {
	EntryID     uuid.UUID
	LineNo      int
	Date        ledger.Date
	Description string // "" if the entry has none
	Direction   ledger.Direction
	AmountMinor int64
	Running     int64
}

// Statement is one page of an account's posted lines.
type Statement struct {
	Asset   string
	Opening int64 // the balance before From, the same on every page
	Lines   []StatementLine
	Next    *StatementPosition // nil on the last page
}

// Balance returns the current balance of one of the tenant's accounts, or
// ErrNotFound. It reads the balance row without locking it, so it never
// waits for a posting.
func (s *Store) Balance(ctx context.Context, tenant, account uuid.UUID) (AccountBalance, error) {
	var out AccountBalance
	err := s.inTenantReadTx(ctx, tenant, func(tx pgx.Tx) error {
		q := db.New(tx)
		a, err := q.GetAccount(ctx, account)
		if err != nil {
			return notFoundOr("get account", err)
		}
		row, err := q.GetBalance(ctx, account)
		if err != nil {
			return wrap("get balance", err) // every account has a row, so not ErrNotFound
		}
		t := ledger.AccountType(a.Type)
		out = AccountBalance{AccountID: a.ID, Asset: a.AssetCode, Balance: toBalance(row)}
		if out.Posted, err = out.Balance.Posted(t); err != nil {
			return wrap("posted balance", err)
		}
		out.Available, err = out.Balance.Available(t)
		return wrap("available balance", err)
	})
	return out, err
}

// BalanceAsOf returns the balance over the posted lines dated on or before
// date (ADR-0002), or ErrNotFound.
func (s *Store) BalanceAsOf(ctx context.Context, tenant, account uuid.UUID, date ledger.Date) (DatedBalance, error) {
	var out DatedBalance
	err := s.inTenantReadTx(ctx, tenant, func(tx pgx.Tx) error {
		q := db.New(tx)
		a, err := q.GetAccount(ctx, account)
		if err != nil {
			return notFoundOr("get account", err)
		}
		sum, err := q.PostedTotalsThrough(ctx, db.PostedTotalsThroughParams{AccountID: account, Through: toDate(date)})
		if err != nil {
			return overflowOr("posted totals", err)
		}
		out = DatedBalance{AccountID: a.ID, Asset: a.AssetCode, Debits: sum.Debits, Credits: sum.Credits}
		out.Posted, err = ledger.AccountType(a.Type).Net(sum.Debits, sum.Credits)
		return wrap("balance as of", err)
	})
	return out, err
}

// Statement returns one page of an account's posted lines in the order
// (effective date, entry id, line number), or ErrNotFound.
//
//  1. Read the account; its type decides which direction adds.
//  2. On the first page, add up everything before From: the opening balance.
//     On a later page both balances come from the position.
//  3. Read one line more than the page holds. If it is there, there is a
//     next page.
//  4. Walk the lines, adding each to the running balance.
func (s *Store) Statement(ctx context.Context, tenant uuid.UUID, in StatementInput) (Statement, error) {
	var out Statement
	err := s.inTenantReadTx(ctx, tenant, func(tx pgx.Tx) error {
		q := db.New(tx)
		a, err := q.GetAccount(ctx, in.Account)
		if err != nil {
			return notFoundOr("get account", err)
		}
		t := ledger.AccountType(a.Type)

		var after StatementPosition
		if in.After != nil {
			after = *in.After
		} else {
			// The zero entry id sorts before every real one, so this position
			// is just before the first line dated From.
			after = StatementPosition{Date: in.From}
			sum, err := q.PostedTotalsBefore(ctx, db.PostedTotalsBeforeParams{AccountID: in.Account, Before: toDate(in.From)})
			if err != nil {
				return overflowOr("opening totals", err)
			}
			if after.Opening, err = t.Net(sum.Debits, sum.Credits); err != nil {
				return wrap("opening balance", err)
			}
			after.Running = after.Opening
		}
		out.Asset, out.Opening = a.AssetCode, after.Opening

		rows, err := q.StatementLines(ctx, db.StatementLinesParams{
			AccountID: in.Account, Through: toDate(in.To),
			AfterDate: toDate(after.Date), AfterEntry: after.EntryID,
			AfterLine: int32(after.LineNo), // #nosec G115 -- the API checks the range
			MaxLines:  int32(in.Limit) + 1, // #nosec G115 -- at most 500
		})
		if err != nil {
			return wrap("statement lines", err)
		}
		more := len(rows) > in.Limit
		if more {
			rows = rows[:in.Limit]
		}
		for _, r := range rows {
			l, err := toStatementLine(t, after.Running, r)
			if err != nil {
				return err
			}
			out.Lines = append(out.Lines, l)
			after.Date, after.EntryID, after.LineNo, after.Running = l.Date, l.EntryID, l.LineNo, l.Running
		}
		if more {
			out.Next = &after
		}
		return nil
	})
	return out, err
}

// toStatementLine converts r and applies it to the balance before it.
func toStatementLine(t ledger.AccountType, before int64, r db.StatementLinesRow) (StatementLine, error) {
	date, err := fromDate(r.EffectiveDate)
	if err != nil {
		return StatementLine{}, err
	}
	l := StatementLine{
		EntryID: r.EntryID, LineNo: int(r.LineNo), Date: date, Description: r.Description.String,
		Direction: ledger.Direction(r.Direction), AmountMinor: r.AmountMinor,
	}
	var change int64
	switch l.Direction {
	case ledger.Debit:
		change, err = t.Net(l.AmountMinor, 0)
	case ledger.Credit:
		change, err = t.Net(0, l.AmountMinor)
	default:
		err = fmt.Errorf("unknown direction %q", l.Direction)
	}
	if err != nil {
		return StatementLine{}, wrap("statement line", err)
	}
	l.Running, err = money.Add(before, change)
	return l, wrap("running balance", err)
}

// overflowOr turns PostgreSQL's "bigint out of range" into money.ErrOverflow
// and wraps any other error.
func overflowOr(op string, err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "22003" {
		return fmt.Errorf("store: %s: %w: %w", op, money.ErrOverflow, err)
	}
	return wrap(op, err)
}
