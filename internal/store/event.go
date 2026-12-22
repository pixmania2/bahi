package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/money"
	"github.com/pixmania2/bahi/internal/store/db"
)

// The outbox row holds the complete event (ADR-0004), in the form of the
// platform contract contracts/bahi/v1/events.

const eventTopic = "ledger.entries.v1"

// eventTypes gives the event that announces an entry of each kind.
var eventTypes = map[ledger.Kind]string{
	ledger.KindPost:    "ledger.entry.posted.v1",
	ledger.KindCommit:  "ledger.entry.posted.v1",
	ledger.KindPending: "ledger.entry.pending.v1",
	ledger.KindVoid:    "ledger.entry.voided.v1",
}

// cloudEvent is the CloudEvents 1.0 envelope (envelope.schema.json).
type cloudEvent struct {
	SpecVersion     string     `json:"specversion"`
	ID              uuid.UUID  `json:"id"`
	Source          string     `json:"source"`
	Type            string     `json:"type"`
	Subject         string     `json:"subject"`
	Time            time.Time  `json:"time"`
	DataContentType string     `json:"datacontenttype"`
	DataSchema      string     `json:"dataschema"`
	PartitionKey    string     `json:"partitionkey"`
	TenantID        uuid.UUID  `json:"tenantid"`
	Traceparent     string     `json:"traceparent,omitempty"`
	Data            entryEvent `json:"data"`
}

// entryEvent is the data of all the types in eventTypes. A voided event has
// no lines member. Pointers are the members that may be null.
type entryEvent struct {
	EntryID         string           `json:"entry_id"`
	LedgerID        string           `json:"ledger_id"`
	Kind            string           `json:"kind"`
	EffectiveDate   string           `json:"effective_date"`
	Description     *string          `json:"description"`
	ExternalRef     *eventRef        `json:"external_ref"`
	ReversesEntryID *string          `json:"reverses_entry_id"`
	ResolvesEntryID *string          `json:"resolves_entry_id"`
	CreatedAt       time.Time        `json:"created_at"`
	Lines           []eventLine      `json:"lines,omitempty"`
	Accounts        []accountVersion `json:"accounts"`
}

type eventRef struct {
	System string `json:"system"`
	ID     string `json:"id"`
}

type eventLine struct {
	LineNo      int    `json:"line_no"`
	AccountID   string `json:"account_id"`
	AccountCode string `json:"account_code"`
	Asset       string `json:"asset"`
	Direction   string `json:"direction"`
	AmountMinor string `json:"amount_minor"`
}

type accountVersion struct {
	AccountID string `json:"account_id"`
	Version   int64  `json:"version"`
}

// insertEntryEvent writes the outbox row of an entry (step P8). moved are the
// lines that moved the balances (see record), and balances the touched
// accounts' rows after the entry.
func insertEntryEvent(ctx context.Context, q *db.Queries, tenant uuid.UUID, e Entry, moved []ledger.Line,
	balances map[ledger.AccountID]ledger.Balance, traceparent string,
) error {
	id, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("store: new event id: %w", err)
	}
	typ := eventTypes[e.Kind]
	ev := cloudEvent{
		SpecVersion: "1.0", ID: id, Source: "urn:bahi:ledger:" + e.LedgerID.String(),
		Type: typ, Subject: e.ID.String(), Time: e.CreatedAt,
		DataContentType: "application/json", DataSchema: "urn:bahi:schema:" + typ,
		PartitionKey: e.LedgerID.String(), TenantID: tenant, Traceparent: traceparent,
		Data: newEntryEvent(e, moved, balances),
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("store: encode event: %w", err)
	}
	return wrap("insert outbox", q.InsertOutbox(ctx, db.InsertOutboxParams{
		EventID: id, Topic: eventTopic, PartitionKey: ev.PartitionKey, Type: ev.Type, Subject: ev.Subject,
		Traceparent: optionalText(traceparent), Payload: payload,
	}))
}

func newEntryEvent(e Entry, moved []ledger.Line, balances map[ledger.AccountID]ledger.Balance) entryEvent {
	out := entryEvent{
		EntryID: e.ID.String(), LedgerID: e.LedgerID.String(), Kind: string(e.Kind),
		EffectiveDate: e.EffectiveDate.String(), CreatedAt: e.CreatedAt,
		ReversesEntryID: idOrNull(e.Reverses), ResolvesEntryID: idOrNull(e.Resolves),
	}
	if e.Description != "" {
		out.Description = &e.Description
	}
	if e.ExternalRef != (ledger.ExternalRef{}) {
		out.ExternalRef = &eventRef{System: e.ExternalRef.System, ID: e.ExternalRef.ID}
	}
	for _, l := range e.Lines {
		direction := "debit"
		if l.Direction == ledger.Credit {
			direction = "credit"
		}
		out.Lines = append(out.Lines, eventLine{
			LineNo: l.LineNo, AccountID: l.AccountID.String(), AccountCode: e.AccountCodes[l.AccountID],
			Asset: l.Asset, Direction: direction, AmountMinor: money.FormatMinor(l.AmountMinor),
		})
	}
	seen := make(map[ledger.AccountID]bool, len(balances))
	for _, l := range moved {
		if !seen[l.AccountID] { // one version per account, however many lines
			seen[l.AccountID] = true
			out.Accounts = append(out.Accounts, accountVersion{l.AccountID.String(), balances[l.AccountID].Version})
		}
	}
	return out
}

func idOrNull(id ledger.EntryID) *string {
	if id.IsZero() {
		return nil
	}
	s := id.String()
	return &s
}
