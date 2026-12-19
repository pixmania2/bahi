package problem

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/pixmania2/bahi/internal/api/reqinfo"
)

func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("body is not JSON: %v\n%s", err, rec.Body)
	}
	return body
}

func TestWrite(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(reqinfo.With(req.Context(), &reqinfo.Info{TraceID: "4bf92f3577b34da6a3ce929d0e0e4736"}))
	Write(rec, req, Forbidden, "no scope", map[string]any{"scope": "ledger:write", "status": 999, "instance": "x"})

	if rec.Code != http.StatusForbidden {
		t.Errorf("status = %d, want 403", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != ContentType {
		t.Errorf("Content-Type = %q, want %q", ct, ContentType)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", cc)
	}
	body := decodeBody(t, rec)
	want := map[string]any{
		"type":     "urn:bahi:problem:forbidden",
		"title":    "Forbidden",
		"status":   float64(403), // an extension cannot override it
		"detail":   "no scope",
		"instance": "urn:trace:4bf92f3577b34da6a3ce929d0e0e4736", // nor this
		"scope":    "ledger:write",
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("%s = %v, want %v", k, body[k], v)
		}
	}
}

// An empty detail falls back to the title, so detail is always present.
func TestWriteEmptyDetailUsesTitle(t *testing.T) {
	rec := httptest.NewRecorder()
	Write(rec, httptest.NewRequest(http.MethodGet, "/", nil), Unauthenticated, "", nil)
	if got := decodeBody(t, rec)["detail"]; got != Unauthenticated.Title {
		t.Errorf("detail = %v, want the title %q", got, Unauthenticated.Title)
	}
}

func TestWriteValidationHasErrorsArray(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteValidation(rec, httptest.NewRequest(http.MethodPost, "/", nil), "", nil)
	body := decodeBody(t, rec)
	if errs, ok := body["errors"].([]any); !ok || len(errs) != 0 {
		t.Errorf("errors = %#v, want an empty array", body["errors"])
	}
	if body["type"] != "urn:bahi:problem:validation-failed" || rec.Code != 400 {
		t.Errorf("type %v status %d", body["type"], rec.Code)
	}
}

// TestCatalogueMatchesDesign reads the table in docs/design.md §7.3 and
// checks that Catalogue has the same slugs with the same statuses, in the
// same order, one for one. A new row in the design fails this test until
// the code has it too, and the other way round.
func TestCatalogueMatchesDesign(t *testing.T) {
	f, err := os.Open("../../../docs/design.md")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	type row struct {
		slug   string
		status int
	}
	var rows []row
	in := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "### 7.3 "):
			in = true
		case in && strings.HasPrefix(line, "### "):
			in = false
		case in && strings.HasPrefix(line, "| `"):
			cells := strings.Split(line, "|")
			slug := strings.Trim(strings.TrimSpace(cells[1]), "`")
			status, err := strconv.Atoi(strings.TrimSpace(cells[2]))
			if err != nil {
				t.Fatalf("design §7.3 row %q: status: %v", line, err)
			}
			rows = append(rows, row{slug, status})
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatal("found no rows in design §7.3")
	}

	var got []row
	for _, p := range Catalogue {
		got = append(got, row{p.Slug, p.Status})
	}
	if len(got) != len(rows) {
		t.Fatalf("Catalogue has %d rows, design §7.3 has %d\ncode:   %v\ndesign: %v", len(got), len(rows), got, rows)
	}
	for i := range rows {
		if got[i] != rows[i] {
			t.Errorf("row %d: code %v, design %v", i+1, got[i], rows[i])
		}
	}

	seen := map[string]bool{}
	for _, p := range Catalogue {
		if p.Title == "" {
			t.Errorf("%s has no title", p.Slug)
		}
		if seen[p.Slug] {
			t.Errorf("%s appears twice", p.Slug)
		}
		seen[p.Slug] = true
	}
}
