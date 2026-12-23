package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/testdb"
	"github.com/pixmania2/bahi/internal/verify"
)

func verifyEnv(t *testing.T) func(string) string {
	url := testdb.URL(t, testdb.Verify)
	return func(k string) string {
		if k == envVerifyDatabaseURL {
			return url
		}
		return ""
	}
}

func runVerifyCmd(env func(string) string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(append([]string{"verify"}, args...), env, &out, &errOut)
	return code, out.String(), errOut.String()
}

// plantBrokenBalance gives a tenant one account whose balance row claims a
// posted debit that no entry explains: checks 2 and 3 must fail.
func plantBrokenBalance(t *testing.T) (tenant, account uuid.UUID) {
	t.Helper()
	tenant, account = testdb.NewTenant(t), uuid.New()
	ledger := uuid.New()
	ctx := context.Background()
	for _, s := range []struct {
		sql  string
		args []any
	}{
		{`insert into ledgers (id, tenant_id, name) values ($1, $2, 'Books')`, []any{ledger, tenant}},
		{`insert into assets (tenant_id, code, kind, scale) values ($1, 'INR', 'currency', 2)`, []any{tenant}},
		{`insert into accounts (id, tenant_id, ledger_id, code, name, asset_code, type)
		  values ($1, $2, $3, '1000', 'Bank', 'INR', 'asset')`, []any{account, tenant, ledger}},
		{`insert into account_balances (account_id, tenant_id, debits_posted, limit_debits, limit_credits)
		  values ($1, $2, 5, false, false)`, []any{account, tenant}},
	} {
		if _, err := testdb.Pool(t, testdb.Superuser).Exec(ctx, s.sql, s.args...); err != nil {
			t.Fatal(err)
		}
	}
	return tenant, account
}

func TestVerifyClean(t *testing.T) {
	code, out, errOut := runVerifyCmd(verifyEnv(t), "--tenant", testdb.NewTenant(t).String())
	if code != exitOK || !strings.HasSuffix(out, "clean: 11 checks on 0 entries\n") || errOut != "" {
		t.Errorf("exit %d\n%s%s", code, out, errOut)
	}
}

func TestVerifyViolation(t *testing.T) {
	tenant, account := plantBrokenBalance(t)
	code, out, _ := runVerifyCmd(verifyEnv(t), "--tenant", tenant.String())
	if code != exitViolation {
		t.Errorf("exit %d, want %d", code, exitViolation)
	}
	for _, want := range []string{
		"ok     1  Balanced entries\n",
		"FAIL   3  No drift: 1 violation(s)\n",
		"tenant " + tenant.String() + "  account " + account.String() + ": ",
		"violations: 2 of 11 checks failed on 0 entries\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}
	// Without --tenant every tenant is checked, this one included.
	if code, out, _ := runVerifyCmd(verifyEnv(t)); code != exitViolation || !strings.Contains(out, account.String()) {
		t.Errorf("all tenants: exit %d\n%s", code, out)
	}
}

func TestVerifyJSON(t *testing.T) {
	tenant, account := plantBrokenBalance(t)
	code, out, _ := runVerifyCmd(verifyEnv(t), "--json", "--tenant", tenant.String())
	var r verify.Report
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if code != exitViolation || r.Clean || len(r.Checks) != 11 {
		t.Fatalf("exit %d, %+v", code, r)
	}
	if c := r.Checks[2]; c.Invariant != 3 || c.Violations != 1 || c.Rows[0].Subject != "account "+account.String() {
		t.Errorf("check 3 = %+v", c)
	}
}

// Anything that stops the checks from running exits 1, never 2: a script
// reads 2 as a broken ledger.
func TestVerifyErrors(t *testing.T) {
	for name, tt := range map[string]struct {
		env    func(string) string
		args   []string
		stderr string
	}{
		"no database URL":  {noEnv, nil, envVerifyDatabaseURL + " is not set"},
		"unknown flag":     {noEnv, []string{"--frobnicate"}, "Usage:"},
		"extra argument":   {noEnv, []string{"now"}, "Usage:"},
		"malformed tenant": {noEnv, []string{"--tenant", "x"}, "must be a tenant id"},
		"zero tenant":      {noEnv, []string{"--tenant", uuid.Nil.String()}, "must be a tenant id"},
	} {
		t.Run(name, func(t *testing.T) {
			if code, out, errOut := runVerifyCmd(tt.env, tt.args...); code != exitError || out != "" || !strings.Contains(errOut, tt.stderr) {
				t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
		})
	}
	t.Run("unknown tenant", func(t *testing.T) {
		code, out, errOut := runVerifyCmd(verifyEnv(t), "--tenant", uuid.NewString())
		if code != exitError || out != "" || !strings.Contains(errOut, "no tenant with that id") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
		}
	})
}
