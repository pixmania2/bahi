package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// The trading activity is a fixed, plausible data set: about 40 balanced
// entries in date order, from January to March 2026.
func TestActivity(t *testing.T) {
	postings := activity(seed)
	if n := len(postings); n < 38 || n > 45 {
		t.Errorf("%d postings, want about 40", n)
	}
	refs := map[string]bool{}
	last := "2026-01-01"
	for _, p := range postings {
		var debits, credits int64
		for _, l := range p.lines {
			if l.AmountMinor <= 0 {
				t.Errorf("%s: amount %d on %s", p.ref, l.AmountMinor, l.AccountCode)
			}
			if l.Direction == debit {
				debits += l.AmountMinor
			} else {
				credits += l.AmountMinor
			}
		}
		if debits != credits || debits == 0 {
			t.Errorf("%s: debits %d, credits %d", p.ref, debits, credits)
		}
		if p.date < last || p.date > "2026-03-31" {
			t.Errorf("%s: date %s after %s", p.ref, p.date, last)
		}
		last = p.date
		if refs[p.ref] {
			t.Errorf("%s is used twice", p.ref)
		}
		refs[p.ref] = true
	}
	// The scenario refers to these by number.
	for _, ref := range []string{"SAL-001", "RCT-006"} {
		if !refs[ref] {
			t.Errorf("no posting %s", ref)
		}
	}

	if !reflect.DeepEqual(postings, activity(seed)) {
		t.Error("the same seed gave different postings")
	}
	if reflect.DeepEqual(postings, activity(seed+1)) {
		t.Error("another seed gave the same postings")
	}
}

func TestTaxAndRounding(t *testing.T) {
	// 100.05 at 18% is 18.009, so 18.01: the odd paisa goes to SGST.
	if c, s, i := gst(100_05, false); c != 900 || s != 901 || i != 0 {
		t.Errorf("gst in the state = %d %d %d", c, s, i)
	}
	if c, s, i := gst(100_05, true); c != 0 || s != 0 || i != 1801 {
		t.Errorf("gst between states = %d %d %d", c, s, i)
	}
	for amount, want := range map[int64][2]int64{
		11800: {11800, 0}, 11849: {11800, -49}, 11850: {11900, 50}, 11899: {11900, 1},
	} {
		if r, d := roundToRupee(amount); r != want[0] || d != want[1] {
			t.Errorf("roundToRupee(%d) = %d, %d; want %v", amount, r, d, want)
		}
	}
}

func TestRupees(t *testing.T) {
	for minor, want := range map[int64]string{
		0: "0.00", 5: "0.05", -5: "-0.05", 99900: "999.00", 100000: "1,000.00", -100000: "-1,000.00",
		14230050: "1,42,300.50", 1234567890: "1,23,45,678.90",
		-9223372036854775808: "-92,23,37,20,36,85,47,758.08",
	} {
		if got := rupees(minor); got != want {
			t.Errorf("rupees(%d) = %s, want %s", minor, got, want)
		}
	}
}

// Any answer the scenario does not expect must stop it with an error, or
// the CI job would pass on a broken API.
func TestUnexpectedAnswers(t *testing.T) {
	answer := func(status int, body string) *client {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return &client{base: srv.URL, out: io.Discard}
	}
	ctx := context.Background()
	const limit = `{"type":"urn:bahi:problem:limit-exceeded","status":409,"detail":"too much"}`

	if err := runScenario(ctx, answer(500, `{"type":"urn:bahi:problem:internal"}`)); err == nil ||
		!strings.Contains(err.Error(), "got 500 internal, want 201") {
		t.Errorf("a 500 gave error %v", err)
	}
	if _, err := answer(200, `{}`).do(ctx, 201, "POST", "/v1/entries", "k", nil, nil, ""); err == nil {
		t.Error("do accepted 200 for 201")
	}
	if err := answer(409, limit).refused(ctx, "limit-exceeded", "POST", "/v1/entries", "k", nil, ""); err != nil {
		t.Errorf("the expected refusal gave %v", err)
	}
	if err := answer(409, limit).refused(ctx, "period-closed", "POST", "/v1/entries", "k", nil, ""); err == nil {
		t.Error("refused accepted another problem")
	}
	if err := answer(201, `{}`).refused(ctx, "limit-exceeded", "POST", "/v1/entries", "k", nil, ""); err == nil {
		t.Error("refused accepted a success")
	}
}

// The demo is an outside caller: it uses the standard library only, so it
// can reach neither the database nor any Bahi package.
func TestImports(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	if got := strings.Fields(string(out)); !reflect.DeepEqual(got, []string{"github.com/pixmania2/bahi/cmd/bahi-demo"}) {
		t.Errorf("imports outside the standard library: %v", got)
	}
}
