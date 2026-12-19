package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/testdb"
)

const testPepper = "test-pepper-0123456789abcdefghijklmnop"

// adminEnv is the environment an operator would set: the owner URL of the
// test database and a pepper.
func adminEnv(t *testing.T) func(string) string {
	env := map[string]string{
		envAdminDatabaseURL: testdb.URL(t, testdb.Owner),
		envKeyPepper:        testPepper,
	}
	return func(k string) string { return env[k] }
}

// admin runs `bahi admin args...` and returns the exit code and output.
func admin(env func(string) string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(append([]string{"admin"}, args...), env, &out, &errOut)
	return code, out.String(), errOut.String()
}

func mustCreateTenant(t *testing.T, env func(string) string) uuid.UUID {
	t.Helper()
	code, out, errOut := admin(env, "create-tenant", "--name", "admin-test-"+uuid.NewString())
	if code != exitOK {
		t.Fatalf("create-tenant exit %d: %s", code, errOut)
	}
	id, err := uuid.Parse(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("create-tenant printed %q: %v", out, err)
	}
	return id
}

// parseKeyOutput reads "key_id: <id>\nkey: <key>\n".
func parseKeyOutput(t *testing.T, out string) (uuid.UUID, string) {
	t.Helper()
	var idStr, key string
	for line := range strings.Lines(out) {
		k, v, _ := strings.Cut(strings.TrimSpace(line), ": ")
		switch k {
		case "key_id":
			idStr = v
		case "key":
			key = v
		}
	}
	id, err := uuid.Parse(idStr)
	if err != nil || key == "" {
		t.Fatalf("unexpected create-key output %q", out)
	}
	return id, key
}

func TestAdminCreateTenant(t *testing.T) {
	env := adminEnv(t)
	id := mustCreateTenant(t, env)
	if id.Version() != 7 {
		t.Errorf("tenant id version = %d, want 7 (ADR-0009)", id.Version())
	}
	var n int
	err := testdb.Pool(t, testdb.Owner).QueryRow(context.Background(),
		`select count(*) from tenants where id = $1`, id).Scan(&n)
	if err != nil || n != 1 {
		t.Fatalf("tenant row count = %d, err %v", n, err)
	}
}

func TestAdminCreateTenantDuplicateName(t *testing.T) {
	env := adminEnv(t)
	name := "dup-" + uuid.NewString()
	if code, _, errOut := admin(env, "create-tenant", "--name", name); code != exitOK {
		t.Fatalf("first create-tenant: %s", errOut)
	}
	code, _, errOut := admin(env, "create-tenant", "--name", name)
	if code != exitError || !strings.Contains(errOut, "already exists") {
		t.Errorf("second create-tenant: exit %d, stderr %q", code, errOut)
	}
}

// Acceptance: create-key twice yields different keys and different hashes;
// the stored hash is SHA-256(pepper || key); the key is not in stderr.
func TestAdminCreateKeyTwice(t *testing.T) {
	env := adminEnv(t)
	tenant := mustCreateTenant(t, env)

	type result struct {
		id  uuid.UUID
		key string
	}
	var got []result
	for range 2 {
		code, out, errOut := admin(env, "create-key", "--tenant", tenant.String(),
			"--scopes", "ledger:read,ledger:write", "--label", "test key")
		if code != exitOK {
			t.Fatalf("create-key exit %d: %s", code, errOut)
		}
		id, key := parseKeyOutput(t, out)
		if strings.Contains(errOut, key) {
			t.Errorf("stderr contains the key: %q", errOut)
		}
		got = append(got, result{id, key})
	}
	if got[0].key == got[1].key {
		t.Fatal("two create-key runs gave the same key")
	}

	owner := testdb.Pool(t, testdb.Owner)
	var hashes [][]byte
	for _, r := range got {
		var hash []byte
		var scopes []string
		var tenantID uuid.UUID
		err := owner.QueryRow(context.Background(),
			`select key_hash, scopes, tenant_id from api_keys where id = $1`, r.id).Scan(&hash, &scopes, &tenantID)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(hash, auth.HashKey([]byte(testPepper), r.key)) {
			t.Errorf("stored hash is not SHA-256(pepper || key)")
		}
		if tenantID != tenant || strings.Join(scopes, ",") != "ledger:read,ledger:write" {
			t.Errorf("stored tenant %s scopes %v", tenantID, scopes)
		}
		hashes = append(hashes, hash)
	}
	if bytes.Equal(hashes[0], hashes[1]) {
		t.Error("the two keys have the same key_hash")
	}

	// The plaintext is nowhere in the table.
	var leaks int
	err := owner.QueryRow(context.Background(),
		`select count(*) from api_keys k where strpos(k::text, $1) > 0 or strpos(k::text, $2) > 0`,
		got[0].key, got[1].key).Scan(&leaks)
	if err != nil || leaks != 0 {
		t.Errorf("rows containing a plaintext key: %d (err %v)", leaks, err)
	}
}

func TestAdminErrors(t *testing.T) {
	env := adminEnv(t)
	tenant := mustCreateTenant(t, env).String()
	shortPepper := func(k string) string {
		if k == envKeyPepper {
			return "short"
		}
		return env(k)
	}
	noURL := func(k string) string {
		if k == envAdminDatabaseURL {
			return ""
		}
		return env(k)
	}

	tests := []struct {
		name    string
		env     func(string) string
		args    []string
		code    int
		message string
	}{
		{"no sub-command", env, nil, exitUsage, "Usage:"},
		{"unknown sub-command", env, []string{"drop-tenant"}, exitUsage, "unknown sub-command"},
		{"tenant name missing", env, []string{"create-tenant"}, exitUsage, "--name is required"},
		{"bad tenant id", env, []string{"create-key", "--tenant", "x", "--scopes", "ledger:read", "--label", "l"}, exitUsage, "UUID"},
		{"unknown scope", env, []string{"create-key", "--tenant", tenant, "--scopes", "ledger:admin", "--label", "l"}, exitUsage, "unknown scope"},
		{"no scopes", env, []string{"create-key", "--tenant", tenant, "--label", "l"}, exitUsage, "at least one scope"},
		{"no label", env, []string{"create-key", "--tenant", tenant, "--scopes", "ledger:read"}, exitUsage, "--label is required"},
		{"short pepper", shortPepper, []string{"create-key", "--tenant", tenant, "--scopes", "ledger:read", "--label", "l"}, exitError, "BAHI_KEY_PEPPER"},
		{"no database URL", noURL, []string{"create-tenant", "--name", "x"}, exitError, "BAHI_ADMIN_DATABASE_URL"},
		{"bad key id", env, []string{"revoke-key", "--key-id", "bahi_abc"}, exitUsage, "not the key itself"},
		{"unknown key id", env, []string{"revoke-key", "--key-id", uuid.NewString()}, exitError, "no key with that id"},
		{"unknown tenant", env, []string{"create-key", "--tenant", uuid.NewString(), "--scopes", "ledger:read", "--label", "l"}, exitError, "no tenant with that id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, out, errOut := admin(tt.env, tt.args...)
			if code != tt.code {
				t.Errorf("exit = %d, want %d; stderr %q", code, tt.code, errOut)
			}
			if !strings.Contains(errOut, tt.message) {
				t.Errorf("stderr = %q, want it to contain %q", errOut, tt.message)
			}
			if strings.Contains(out, auth.KeyPrefix) {
				t.Errorf("a key was printed on failure: %q", out)
			}
		})
	}
}

// revoke-key sets revoked_at; revoking again keeps the first time; the key
// then fails authentication (the auth package tests the 401 itself).
func TestAdminRevokeKey(t *testing.T) {
	env := adminEnv(t)
	tenant := mustCreateTenant(t, env)
	code, out, errOut := admin(env, "create-key", "--tenant", tenant.String(), "--scopes", "ledger:read", "--label", "revoke me")
	if code != exitOK {
		t.Fatalf("create-key: %s", errOut)
	}
	id, _ := parseKeyOutput(t, out)

	revokedAt := func() time.Time {
		var at *time.Time
		if err := testdb.Pool(t, testdb.Owner).QueryRow(context.Background(),
			`select revoked_at from api_keys where id = $1`, id).Scan(&at); err != nil {
			t.Fatal(err)
		}
		if at == nil {
			t.Fatal("revoked_at is null")
		}
		return *at
	}

	code, out, errOut = admin(env, "revoke-key", "--key-id", id.String())
	if code != exitOK || !strings.Contains(out, "revoked_at: ") {
		t.Fatalf("revoke-key: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	first := revokedAt()

	if code, _, errOut := admin(env, "revoke-key", "--key-id", id.String()); code != exitOK {
		t.Fatalf("second revoke-key: exit %d: %s", code, errOut)
	}
	if again := revokedAt(); !again.Equal(first) {
		t.Errorf("second revoke changed revoked_at from %v to %v", first, again)
	}
}
