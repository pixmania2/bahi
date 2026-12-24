package api

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	contract "github.com/pixmania2/bahi/api"
	"github.com/pixmania2/bahi/internal/eventschema"
	"github.com/pixmania2/bahi/internal/testdb"
)

// Bahi writes every event type of the contract, and each fits its schema.
// testdb checks the events of all other tests; this one makes sure that no
// type is missing from them.
func TestEveryEventTypeFitsTheContract(t *testing.T) {
	b := newBooks(t)
	sale := b.mustPost(uuid.NewString(), b.transfer("1000", "4000", 500))
	b.mustAct(sale.ID, "reverse", `{"effective_date":"2026-04-02"}`)
	b.mustAct(b.mustReserve("1000", "4000", 200).ID, "commit", `{"effective_date":"2026-04-02"}`)
	b.mustAct(b.mustReserve("1000", "4000", 100).ID, "void", `{}`)
	b.closeThrough("2026-04-30")
	b.closeThrough("2026-05-31") // now previous_closed_through is a date, not null

	rows, err := testdb.Pool(t, testdb.Verify).Query(context.Background(),
		`select type, payload::text from outbox where tenant_id = $1`, b.tenant)
	if err != nil {
		t.Fatal(err)
	}
	written := map[string]bool{}
	var typ, payload string
	if _, err := pgx.ForEachRow(rows, []any{&typ, &payload}, func() error {
		written[typ] = true
		if err := eventschema.Validate([]byte(payload)); err != nil {
			t.Errorf("%s: %v\n%s", typ, err, payload)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	text, err := contract.Files.ReadFile("events/envelope.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Properties struct {
			Type struct {
				Enum []string `json:"enum"`
			} `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(text, &envelope); err != nil {
		t.Fatal(err)
	}
	want := slices.Sorted(slices.Values(envelope.Properties.Type.Enum))
	if got := slices.Sorted(maps.Keys(written)); !slices.Equal(got, want) {
		t.Errorf("event types written: %v, in the contract: %v", got, want)
	}
}
