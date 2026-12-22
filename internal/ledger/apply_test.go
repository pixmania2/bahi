package ledger

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"testing"

	"github.com/pixmania2/bahi/internal/money"
)

func TestApply(t *testing.T) {
	a, b := acct(1), acct(2)
	// Debit a 30, credit b 30.
	simple := []Line{{1, a, "INR", Debit, 30}, {2, b, "INR", Credit, 30}}
	type rows = map[AccountID]Balance
	tooLarge := func(line int) error {
		return ErrInvalidEntry{fmt.Sprintf("line %d takes an account total past the largest amount allowed", line)}
	}

	tests := []struct {
		name  string
		kind  Kind
		lines []Line
		in    rows
		want  rows
		err   error
	}{
		{"A1 post", KindPost, simple,
			rows{a: {DebitsPosted: 5}, b: {CreditsPosted: 6}},
			rows{a: {DebitsPosted: 35, Version: 1}, b: {CreditsPosted: 36, Version: 1}}, nil},
		{"A2 pending", KindPending, simple,
			rows{a: {DebitsPosted: 5}, b: {CreditsPosted: 6}},
			rows{a: {DebitsPosted: 5, DebitsPending: 30, Version: 1}, b: {CreditsPosted: 6, CreditsPending: 30, Version: 1}}, nil},
		{"A3 commit", KindCommit, simple,
			rows{a: {DebitsPosted: 5, DebitsPending: 40}, b: {CreditsPending: 30}},
			rows{a: {DebitsPosted: 35, DebitsPending: 10, Version: 1}, b: {CreditsPosted: 30, Version: 1}}, nil},
		{"A4 void", KindVoid, simple,
			rows{a: {DebitsPosted: 5, DebitsPending: 40}, b: {CreditsPending: 30}},
			rows{a: {DebitsPosted: 5, DebitsPending: 10, Version: 1}, b: {Version: 1}}, nil},

		{"A5 limit_debits exactly reached", KindPost, simple,
			rows{a: {CreditsPosted: 30, LimitDebits: true}, b: {}},
			rows{a: {DebitsPosted: 30, CreditsPosted: 30, LimitDebits: true, Version: 1}, b: {CreditsPosted: 30, Version: 1}}, nil},
		{"A5 limit_debits exceeded", KindPost, simple,
			rows{a: {CreditsPosted: 29, LimitDebits: true}, b: {}}, nil, ErrLimitExceeded{a, 1}},
		{"A5 limit_credits exactly reached", KindPost, simple,
			rows{a: {}, b: {DebitsPosted: 30, LimitCredits: true}},
			rows{a: {DebitsPosted: 30, Version: 1}, b: {DebitsPosted: 30, CreditsPosted: 30, LimitCredits: true, Version: 1}}, nil},
		{"A5 limit_credits exceeded", KindPost, simple,
			rows{a: {}, b: {DebitsPosted: 29, LimitCredits: true}}, nil, ErrLimitExceeded{b, 2}},
		{"A5 a post counts earlier reservations", KindPost, simple,
			rows{a: {CreditsPosted: 50, DebitsPending: 21, LimitDebits: true}, b: {}}, nil, ErrLimitExceeded{a, 1}},
		{"A5 a reservation cannot overdraw", KindPending, simple,
			rows{a: {CreditsPosted: 29, LimitDebits: true}, b: {}}, nil, ErrLimitExceeded{a, 1}},
		{"A5 pending credits are not funds", KindPending, simple,
			rows{a: {CreditsPending: 100, LimitDebits: true}, b: {}}, nil, ErrLimitExceeded{a, 1}},
		{"A5 names the first line on the account", KindPost,
			[]Line{{1, b, "INR", Debit, 10}, {2, a, "INR", Credit, 10}, {3, a, "INR", Debit, 30}, {4, b, "INR", Credit, 30}},
			rows{a: {LimitDebits: true}, b: {}}, nil, ErrLimitExceeded{a, 2}},
		{"A5 only the state after the whole entry counts", KindPost,
			[]Line{{1, a, "INR", Debit, 30}, {2, a, "INR", Credit, 30}},
			rows{a: {LimitDebits: true}},
			rows{a: {DebitsPosted: 30, CreditsPosted: 30, LimitDebits: true, Version: 1}}, nil},
		{"A5 posted plus pending is above the largest int64", KindPending, simple,
			rows{a: {CreditsPosted: math.MaxInt64, DebitsPosted: math.MaxInt64 - 10, LimitDebits: true}, b: {}}, nil, ErrLimitExceeded{a, 1}},
		// A6: these rows break the limit already, which cannot happen. It
		// makes visible that commit and void do not look at limits.
		{"A6 commit does not check limits", KindCommit, simple,
			rows{a: {DebitsPending: 30, LimitDebits: true}, b: {CreditsPending: 30}},
			rows{a: {DebitsPosted: 30, LimitDebits: true, Version: 1}, b: {CreditsPosted: 30, Version: 1}}, nil},
		{"A6 void does not check limits", KindVoid, simple,
			rows{a: {DebitsPending: 40, LimitDebits: true}, b: {CreditsPending: 30}},
			rows{a: {DebitsPending: 10, LimitDebits: true, Version: 1}, b: {Version: 1}}, nil},

		{"A7 post", KindPost, simple, rows{a: {}, b: {Closed: true}}, nil, ErrAccountClosed{b}},
		{"A7 pending", KindPending, simple, rows{a: {}, b: {Closed: true}}, nil, ErrAccountClosed{b}},
		{"A7 commit", KindCommit, simple, rows{a: {DebitsPending: 30}, b: {CreditsPending: 30, Closed: true}}, nil, ErrAccountClosed{b}},
		{"A7 void is allowed", KindVoid, simple,
			rows{a: {DebitsPending: 30}, b: {CreditsPending: 30, Closed: true}},
			rows{a: {Version: 1}, b: {Closed: true, Version: 1}}, nil},
		{"A7 closed is reported before a limit", KindPost, simple,
			rows{a: {LimitDebits: true}, b: {Closed: true}}, nil, ErrAccountClosed{b}},

		{"A8 posted total reaches the largest int64", KindPost, simple,
			rows{a: {DebitsPosted: math.MaxInt64 - 30}, b: {}},
			rows{a: {DebitsPosted: math.MaxInt64, Version: 1}, b: {CreditsPosted: 30, Version: 1}}, nil},
		{"A8 posted total overflows", KindPost, simple,
			rows{a: {DebitsPosted: math.MaxInt64 - 29}, b: {}}, nil, tooLarge(1)},
		{"A8 pending total overflows", KindPending, simple,
			rows{a: {}, b: {CreditsPending: math.MaxInt64 - 29}}, nil, tooLarge(2)},
		{"A8 commit overflows the posted total", KindCommit, simple,
			rows{a: {DebitsPending: 30, DebitsPosted: math.MaxInt64}, b: {CreditsPending: 30}}, nil, tooLarge(1)},

		{"A9 one version step however many lines", KindPost,
			[]Line{{1, a, "INR", Debit, 10}, {2, a, "INR", Debit, 20}, {3, b, "INR", Credit, 30}},
			rows{a: {Version: 7}, b: {}, acct(3): {Version: 4}}, // account 3 is not touched
			rows{a: {DebitsPosted: 30, Version: 8}, b: {CreditsPosted: 30, Version: 1}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := maps.Clone(tt.in)
			got, err := Apply(tt.kind, tt.lines, tt.in)
			wantErr(t, err, tt.err)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
			if !reflect.DeepEqual(tt.in, before) {
				t.Errorf("Apply changed its input to %+v", tt.in)
			}
		})
	}
}

// A8: states that only a bug can produce give ErrInternal.
func TestApplyInternal(t *testing.T) {
	a, b := acct(1), acct(2)
	lines := func(l Line) []Line { return []Line{l, {2, b, "INR", Credit, 30}} }
	debit := Line{1, a, "INR", Debit, 30}
	tests := []struct {
		name  string
		kind  Kind
		lines []Line
		a     Balance
		cause error // nil means any
	}{
		{"A8 commit of more than is pending", KindCommit, lines(debit), Balance{DebitsPending: 29}, money.ErrNegative},
		{"A8 void of more than is pending", KindVoid, lines(debit), Balance{DebitsPending: 29}, money.ErrNegative},
		{"A8 version overflows", KindPost, lines(debit), Balance{Version: math.MaxInt64}, money.ErrOverflow},
		{"A10 negative amount", KindPost, lines(Line{1, a, "INR", Debit, -30}), Balance{DebitsPosted: 50}, money.ErrNotPositive},
		{"unknown direction", KindPost, lines(Line{1, a, "INR", "X", 30}), Balance{}, nil},
		{"unknown kind", "other", lines(debit), Balance{}, nil},
		{"no balance row", KindPost, lines(Line{1, acct(3), "INR", Debit, 30}), Balance{}, nil},
		{"no lines, as when passing a void's own", KindVoid, nil, Balance{}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Apply(tt.kind, tt.lines, map[AccountID]Balance{a: tt.a, b: {CreditsPending: 30}})
			var internal ErrInternal
			if !errors.As(err, &internal) || got != nil {
				t.Fatalf("got %v, %v; want ErrInternal", got, err)
			}
			if tt.cause != nil && !errors.Is(err, tt.cause) {
				t.Errorf("error = %v, want cause %v", err, tt.cause)
			}
		})
	}
}

// X6: a reversal is applied as a post, so it obeys limits and closed accounts.
func TestReversalObeysAccountRules(t *testing.T) {
	deposit := mustNew(t, goodInput(t)) // debit cash 100, credit sales 100
	rev, err := Reverse(entry(2), deposit, deposit.EffectiveDate, "")
	if err != nil {
		t.Fatal(err)
	}
	// Account 2 received 100 and has since spent 40.
	rows := map[AccountID]Balance{acct(1): {DebitsPosted: 100}, acct(2): {CreditsPosted: 100, DebitsPosted: 40, LimitDebits: true}}
	_, err = Apply(rev.Kind, rev.Lines, rows)
	wantErr(t, err, ErrLimitExceeded{acct(2), 2})

	rows[acct(2)] = Balance{CreditsPosted: 100, Closed: true}
	_, err = Apply(rev.Kind, rev.Lines, rows)
	wantErr(t, err, ErrAccountClosed{acct(2)})

	rows[acct(2)] = Balance{CreditsPosted: 100, LimitDebits: true}
	_, err = Apply(rev.Kind, rev.Lines, rows)
	wantErr(t, err, nil)
}
