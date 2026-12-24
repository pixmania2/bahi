package eventschema

import (
	"io/fs"
	"strings"
	"testing"

	contract "github.com/pixmania2/bahi/api"
)

func example(t *testing.T) string {
	t.Helper()
	text, err := contract.Files.ReadFile("examples/entry-posted.event.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

func TestContractExamples(t *testing.T) {
	names, err := fs.Glob(contract.Files, "examples/*.event.json")
	if err != nil || len(names) == 0 {
		t.Fatalf("examples: %v, %v", names, err)
	}
	for _, name := range names {
		text, err := contract.Files.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := Validate(text); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Each case changes one thing in the valid example. It shows that the checks
// reach the envelope, the data and the shared definitions, and that formats
// count.
func TestRejects(t *testing.T) {
	event := example(t)
	for _, tt := range []struct{ name, old, new string }{
		{"unknown type", `"type": "ledger.entry.posted.v1"`, `"type": "ledger.entry.posted.v2"`},
		{"dataschema of another type", `"dataschema": "urn:bahi:schema:ledger.entry.posted.v1"`, `"dataschema": "urn:bahi:schema:ledger.entry.voided.v1"`},
		{"kind of another type", `"kind": "post"`, `"kind": "pending"`},
		{"missing tenantid", `"tenantid"`, `"tenant"`},
		{"missing data member", `"reverses_entry_id": null,`, ``},
		{"extra data member", `"kind": "post"`, `"kind": "post", "status": "posted"`},
		{"amount as a number", `"amount_minor": "1000000"`, `"amount_minor": 1000000`},
		{"amount of zero", `"amount_minor": "1000000"`, `"amount_minor": "0"`},
		{"not a uuid", `"entry_id": "0193f2a1-0000-7000-8000-0000000000a1"`, `"entry_id": "a1"`},
		{"not a date", `"effective_date": "2026-12-18"`, `"effective_date": "2026-02-30"`},
		{"not a timestamp", `"time": "2026-12-18T06:45:12.123456Z"`, `"time": "2026-12-18 06:45:12"`},
		{"version of zero", `"version": 7`, `"version": 0`},
		{"not JSON", `{`, ``},
	} {
		t.Run(tt.name, func(t *testing.T) {
			changed := strings.Replace(event, tt.old, tt.new, 1)
			if changed == event {
				t.Fatalf("%s is not in the example", tt.old)
			}
			if Validate([]byte(changed)) == nil {
				t.Error("accepted")
			}
		})
	}
}
