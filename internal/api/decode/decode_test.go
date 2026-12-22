package decode

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/pixmania2/bahi/internal/api/problem"
)

type line struct {
	AccountCode string `json:"account_code"`
	Direction   string `json:"direction"`
	AmountMinor Amount `json:"amount_minor"`
}

type request struct {
	Description string            `json:"description"`
	Lines       []line            `json:"lines"`
	Metadata    map[string]string `json:"metadata"`
	Count       int32             `json:"count"`
	Flag        *bool             `json:"flag"`
	Hidden      string            `json:"-"`
}

type amountOnly struct {
	AmountMinor Amount `json:"amount_minor"`
}

// errorsOf decodes body into dst and returns the validation errors, failing
// the test if Decode returned anything else.
func errorsOf(t *testing.T, body string, dst any) []problem.FieldError {
	t.Helper()
	err := Decode(strings.NewReader(body), dst)
	if err == nil {
		return nil
	}
	var de *Error
	if !errors.As(err, &de) {
		t.Fatalf("Decode(%q) error %T %v, want *Error", body, err, err)
	}
	return de.Errors
}

func TestDecodeValid(t *testing.T) {
	var r request
	body := `{"description":"rent","lines":[{"account_code":"1000","direction":"D","amount_minor":"118000"},` +
		`{"account_code":"2000","direction":"C","amount_minor":"118000"}],"metadata":{"k":"v"},"count":3,"flag":null}`
	if errs := errorsOf(t, body, &r); errs != nil {
		t.Fatalf("unexpected errors: %v", errs)
	}
	want := request{
		Description: "rent",
		Lines: []line{
			{AccountCode: "1000", Direction: "D", AmountMinor: 118000},
			{AccountCode: "2000", Direction: "C", AmountMinor: 118000},
		},
		Metadata: map[string]string{"k": "v"},
		Count:    3,
	}
	if !reflect.DeepEqual(r, want) {
		t.Errorf("got %+v\nwant %+v", r, want)
	}
}

// Acceptance: amount forms (design Q15 supersedes the issue's original
// list, which predates the decision: "100" is now the valid form and JSON
// numbers are all rejected).
func TestAmounts(t *testing.T) {
	accepted := map[string]Amount{
		`"100"`:                  100,
		`"0"`:                    0,
		`"-5"`:                   -5, // signed fields; line amounts are checked > 0 by the ledger
		`"9007199254740991"`:     9007199254740991,
		`"9007199254740992"`:     9007199254740992, // no 2^53 cap (ADR-0008)
		`"9223372036854775807"`:  9223372036854775807,
		`"-9223372036854775808"`: -9223372036854775808,
	}
	for in, want := range accepted {
		var a amountOnly
		if errs := errorsOf(t, `{"amount_minor":`+in+`}`, &a); errs != nil {
			t.Errorf("%s rejected: %v", in, errs)
		} else if a.AmountMinor != want {
			t.Errorf("%s decoded to %d, want %d", in, a.AmountMinor, want)
		}
	}

	rejected := []string{
		`1.5`, `1e3`, `100`, `9007199254740991`, `9007199254740992`, // JSON numbers
		`"1.5"`, `"1e3"`, `"0100"`, `"+1"`, `"-0"`, `" 1"`, `""`, `"1_000"`, `"١٠٠"`, // bad strings
		`"9223372036854775808"`, `"-9223372036854775809"`, // outside int64
		`null`, `true`, `["1"]`, `{"v":"1"}`,
	}
	for _, in := range rejected {
		var a amountOnly
		errs := errorsOf(t, `{"amount_minor":`+in+`}`, &a)
		if len(errs) != 1 || errs[0].Pointer != "/amount_minor" {
			t.Errorf("%s: errors %v, want one at /amount_minor", in, errs)
		}
	}
}

func TestAmountPointerInsideArray(t *testing.T) {
	var r request
	errs := errorsOf(t, `{"lines":[{"amount_minor":"1"},{"amount_minor":1.5}]}`, &r)
	want := []problem.FieldError{{Pointer: "/lines/1/amount_minor",
		Reason: "amount must be a base-10 integer string, not a JSON number or other type"}}
	if !reflect.DeepEqual(errs, want) {
		t.Errorf("got %v, want %v", errs, want)
	}
}

// Acceptance: an unknown field is rejected and named. Names match exactly:
// encoding/json alone would accept "Description" for "description".
func TestUnknownFields(t *testing.T) {
	cases := map[string]string{
		`{"descripton":"x"}`:                     "/descripton",
		`{"Description":"x"}`:                    "/Description",
		`{"lines":[{"account_code":"1","x":1}]}`: "/lines/0/x",
		`{"Hidden":"x"}`:                         "/Hidden",
		`{"a/b~c":1}`:                            "/a~1b~0c", // RFC 6901 escaping
	}
	for body, ptr := range cases {
		var r request
		errs := errorsOf(t, body, &r)
		if len(errs) != 1 || errs[0].Pointer != ptr || errs[0].Reason != "unknown field" {
			t.Errorf("%s: errors %v, want unknown field at %s", body, errs, ptr)
		}
	}
}

// Every problem in the body is reported, not only the first.
func TestCollectsAllErrors(t *testing.T) {
	var r request
	errs := errorsOf(t, `{"zzz":1,"count":"3","description":5,"lines":[{"amount_minor":2}],"metadata":{"a":1}}`, &r)
	var got []string
	for _, e := range errs {
		got = append(got, e.Pointer)
	}
	want := []string{"/count", "/description", "/lines/0/amount_minor", "/metadata/a", "/zzz"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("pointers %v, want %v (errors %v)", got, want, errs)
	}
}

func TestTypeChecks(t *testing.T) {
	cases := map[string]string{
		`{"count":1.0}`:        "must be an integer",
		`{"count":2147483648}`: "integer is out of range",
		`{"count":null}`:       "must not be null",
		`{"description":null}`: "must not be null",
		`{"lines":{}}`:         "must be an array",
		`{"lines":[1]}`:        "must be an object",
		`{"metadata":[]}`:      "must be an object",
		`{"flag":"yes"}`:       "must be true or false",
	}
	for body, reason := range cases {
		var r request
		errs := errorsOf(t, body, &r)
		if len(errs) != 1 || errs[0].Reason != reason {
			t.Errorf("%s: errors %v, want reason %q", body, errs, reason)
		}
	}
}

func TestBodyLevelErrors(t *testing.T) {
	cases := map[string]string{
		``:                  "request body is empty",
		`   `:               "request body is empty",
		`{}{}`:              "unexpected data after the JSON document", // acceptance: two documents
		`{} {"a":1}`:        "unexpected data after the JSON document",
		`{} x`:              "unexpected data after the JSON document",
		`{"description":`:   "malformed JSON: unexpected end of input",
		`{"description" 1}`: "malformed JSON at byte 16",
		`[]`:                "must be an object",
		`"x"`:               "must be an object",
	}
	for body, reason := range cases {
		var r request
		errs := errorsOf(t, body, &r)
		if len(errs) != 1 || errs[0].Pointer != "" || errs[0].Reason != reason {
			t.Errorf("%q: errors %v, want %q at the root", body, errs, reason)
		}
	}
}

func TestDuplicateMember(t *testing.T) {
	var a amountOnly
	errs := errorsOf(t, `{"amount_minor":"1","amount_minor":"1000"}`, &a)
	if len(errs) != 1 || errs[0].Pointer != "/amount_minor" || errs[0].Reason != "duplicate member" {
		t.Errorf("errors %v", errs)
	}
}

// Acceptance: a body over 1 MiB is rejected; exactly 1 MiB is not.
func TestBodySize(t *testing.T) {
	pad := func(total int) string {
		prefix, suffix := `{"description":"`, `"}`
		return prefix + strings.Repeat("a", total-len(prefix)-len(suffix)) + suffix
	}
	var r request
	if errs := errorsOf(t, pad(MaxBodyBytes), &r); errs != nil {
		t.Errorf("1 MiB body rejected: %v", errs)
	}
	errs := errorsOf(t, pad(MaxBodyBytes+1), &r)
	if len(errs) != 1 || errs[0].Reason != tooLarge {
		t.Errorf("1 MiB + 1 body: errors %v", errs)
	}
}

func TestErrorCap(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{`)
	for i := range 200 {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"x` + strings.Repeat("y", i) + `":1`)
	}
	b.WriteString(`}`)
	var r request
	if n := len(errorsOf(t, b.String(), &r)); n != MaxErrors {
		t.Errorf("%d errors, want the cap %d", n, MaxErrors)
	}
}

func TestBodyWritesProblem(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"amount_minor":1e3}`))
	var a amountOnly
	if Body(rec, req, &a) {
		t.Fatal("Body returned true")
	}
	if rec.Code != 400 || rec.Header().Get("Content-Type") != problem.ContentType {
		t.Errorf("status %d, content type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), `"pointer":"/amount_minor"`) {
		t.Errorf("body %s", rec.Body)
	}
}

func TestOptionalBody(t *testing.T) {
	for _, tc := range []struct {
		body string
		ok   bool
		want amountOnly
	}{{"", true, amountOnly{}}, {`{"amount_minor":"7"}`, true, amountOnly{7}}, {`{"amount_minor":7}`, false, amountOnly{}}, {" ", false, amountOnly{}}} {
		var got amountOnly
		rec := httptest.NewRecorder()
		if ok := OptionalBody(rec, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body)), &got); ok != tc.ok || got != tc.want {
			t.Errorf("%q: %v, %+v, want %v, %+v", tc.body, ok, got, tc.ok, tc.want)
		}
	}
}

func TestBodyOverLimitThroughHandler(t *testing.T) {
	rec := httptest.NewRecorder()
	big := `{"description":"` + strings.Repeat("a", 2*MaxBodyBytes) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(big))
	var r request
	if Body(rec, req, &r) || rec.Code != 400 || !strings.Contains(rec.Body.String(), tooLarge) {
		t.Errorf("status %d body %s", rec.Code, rec.Body)
	}
}

func TestDecodePanicsOnBadTarget(t *testing.T) {
	for _, dst := range []any{nil, request{}, new(int), (*request)(nil)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Decode(%T) did not panic", dst)
				}
			}()
			_ = Decode(strings.NewReader(`{}`), dst)
		}()
	}
}

func TestAmountMarshal(t *testing.T) {
	b, err := Amount(-42).MarshalJSON()
	if err != nil || string(b) != `"-42"` {
		t.Errorf("got %s, %v", b, err)
	}
	var a Amount
	if err := a.UnmarshalJSON([]byte(`7`)); err == nil {
		t.Error("UnmarshalJSON accepted a number")
	}
}
