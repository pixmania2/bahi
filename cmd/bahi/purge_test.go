package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/pixmania2/bahi/internal/testdb"
)

// What is purged and what is kept is tested in internal/store.
func TestPurge(t *testing.T) {
	tenant := testdb.NewTenant(t)
	super := testdb.Pool(t, testdb.Superuser)
	if _, err := super.Exec(context.Background(), `
		insert into idempotency_keys (tenant_id, key, request_hash, status, lease_token, lease_until, created_at)
		select $1, age::text, sha256('x'), 'in_progress', gen_random_uuid(), now() - age, now() - age
		  from unnest(array['1 day', '8 days']::interval[]) as age`, tenant); err != nil {
		t.Fatal(err)
	}
	url := testdb.URL(t, testdb.Maint)
	env := func(k string) string {
		if k == envMaintDatabaseURL {
			return url
		}
		return ""
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"purge"}, env, &stdout, &stderr)
	if code != exitOK || stdout.String() != "deleted 1 idempotency keys older than 7 days\n" || stderr.Len() > 0 {
		t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	var left string
	if err := super.QueryRow(context.Background(),
		`select string_agg(key, ',') from idempotency_keys where tenant_id = $1`, tenant).Scan(&left); err != nil || left != "1 day" {
		t.Errorf("keys left = %q, %v", left, err)
	}
}

func TestPurgeErrors(t *testing.T) {
	for name, tt := range map[string]struct {
		args   []string
		code   int
		stderr string
	}{
		"no database URL": {nil, exitError, envMaintDatabaseURL + " is not set"},
		"unknown flag":    {[]string{"--days=1"}, exitUsage, "Usage:"},
		"extra argument":  {[]string{"now"}, exitUsage, "Usage:"},
	} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(append([]string{"purge"}, tt.args...), noEnv, &stdout, &stderr)
			if code != tt.code || stdout.Len() > 0 || !strings.Contains(stderr.String(), tt.stderr) {
				t.Errorf("exit %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
			}
		})
	}
}
