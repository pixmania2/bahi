package verify

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/pixmania2/bahi/internal/ledger"
)

// hashRows reads what the content hash covers: one row per line, or one row
// without a line for a void. The rows of an entry follow each other because
// of the ORDER BY.
const hashRows = `
	SELECT e.tenant_id, e.id, e.ledger_id, e.kind, coalesce(to_char(e.effective_date, 'YYYY-MM-DD'), ''),
	       coalesce(e.description, ''), coalesce(e.external_system, ''), coalesce(e.external_id, ''),
	       e.reverses_entry_id, e.resolves_entry_id, e.content_hash,
	       l.line_no, l.account_id, l.asset_code, l.direction, l.amount_minor
	  FROM entries e
	  LEFT JOIN entry_lines l ON l.entry_id = e.id
	 ORDER BY e.id, l.line_no`

// checkHashes recomputes the content hash of every entry and compares it
// with the stored one (spec W2-05, H1). It reads the entries as one stream,
// so memory use does not grow with the ledger.
func (r *Result) checkHashes(ctx context.Context, tx pgx.Tx, tenant uuid.UUID) error {
	with, args := scope(tenant)
	rows, err := tx.Query(ctx, with+hashRows, args...)
	if err != nil {
		return err
	}

	var (
		// The entry being put together, and its tenant.
		current       ledger.Entry
		currentTenant uuid.UUID

		// One row.
		rowTenant, id, ledgerID     uuid.UUID
		kind, date, description     string
		system, externalID          string
		reverses, resolves, account pgtype.UUID
		hash                        []byte
		lineNo                      pgtype.Int4
		asset, direction            pgtype.Text
		amount                      pgtype.Int8
	)
	finish := func() {
		if !current.ID.IsZero() && ledger.Hash(current) != current.ContentHash {
			r.add(Violation{currentTenant, "entry " + current.ID.String(), "the content does not match its hash"})
		}
	}
	_, err = pgx.ForEachRow(rows, []any{
		&rowTenant, &id, &ledgerID, &kind, &date, &description, &system, &externalID,
		&reverses, &resolves, &hash, &lineNo, &account, &asset, &direction, &amount,
	}, func() error {
		if ledger.EntryID(id) != current.ID {
			finish()
			// A date that ParseDate refuses (to_char gives NULL for infinity)
			// becomes the zero date. No entry was hashed with that, so it
			// shows up as a mismatch.
			d, _ := ledger.ParseDate(date)
			currentTenant = rowTenant
			current = ledger.Entry{
				ID: ledger.EntryID(id), LedgerID: ledger.LedgerID(ledgerID), Kind: ledger.Kind(kind),
				EffectiveDate: d, Description: description,
				ExternalRef: ledger.ExternalRef{System: system, ID: externalID},
				Reverses:    ledger.EntryID(reverses.Bytes), // NULL gives the zero id
				Resolves:    ledger.EntryID(resolves.Bytes),
			}
			copy(current.ContentHash[:], hash)
		}
		if lineNo.Valid {
			current.Lines = append(current.Lines, ledger.Line{
				LineNo: int(lineNo.Int32), AccountID: ledger.AccountID(account.Bytes), Asset: asset.String,
				Direction: ledger.Direction(direction.String), AmountMinor: amount.Int64,
			})
		}
		return nil
	})
	if err != nil {
		return err
	}
	finish() // the last entry has no next one to finish it
	return nil
}
