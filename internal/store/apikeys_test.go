package store

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/testdb"
)

// W2-01: the api_keys table (migrations/00003_api_keys.sql).

// insertKey stores a key row as bahi_owner, as `bahi admin` does.
func insertKey(t *testing.T, tenant uuid.UUID, hash []byte, scopes []string, label string) error {
	t.Helper()
	_, err := testdb.Pool(t, testdb.Owner).Exec(context.Background(),
		`insert into api_keys (id, tenant_id, key_hash, scopes, label) values ($1, $2, $3, $4, $5)`,
		newID(t), tenant, hash, scopes, label)
	return err
}

func hash32(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

func TestAPIKeyByHash(t *testing.T) {
	tenant := testdb.NewTenant(t)
	h := hash32(1)
	copy(h, newID(t).String()) // unique per test; the column is unique
	if err := insertKey(t, tenant, h, []string{"ledger:read"}, "lookup"); err != nil {
		t.Fatal(err)
	}
	s := newStore(t, Config{})

	k, err := s.APIKeyByHash(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	if k.TenantID != tenant || !bytes.Equal(k.KeyHash, h) || k.RevokedAt.Valid {
		t.Errorf("got %+v", k)
	}

	// No tenant setting is needed (and none is set): api_keys has no RLS.
	other := bytes.Clone(h)
	other[31] ^= 0xff
	if _, err := s.APIKeyByHash(context.Background(), other); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown hash: err = %v, want ErrNotFound", err)
	}
}

// bahi_app may read api_keys but never write them.
func TestAPIKeysAppPrivileges(t *testing.T) {
	tenant := testdb.NewTenant(t)
	h := hash32(2)
	copy(h, newID(t).String())
	if err := insertKey(t, tenant, h, []string{"ledger:read"}, "privileges"); err != nil {
		t.Fatal(err)
	}
	app := testdb.Pool(t, testdb.App)
	ctx := context.Background()

	var n int
	if err := app.QueryRow(ctx, `select count(*) from api_keys where key_hash = $1`, h).Scan(&n); err != nil || n != 1 {
		t.Fatalf("select as bahi_app: n = %d, err %v", n, err)
	}
	for _, sql := range []string{
		`insert into api_keys (id, tenant_id, key_hash, scopes, label) values (gen_random_uuid(), '` + tenant.String() + `', '\x00', '{ledger:read}', 'x')`,
		`update api_keys set revoked_at = now() where tenant_id = '` + tenant.String() + `'`,
		`update api_keys set scopes = '{ledger:system}' where tenant_id = '` + tenant.String() + `'`,
		`delete from api_keys where tenant_id = '` + tenant.String() + `'`,
	} {
		_, err := app.Exec(ctx, sql)
		wantCode(t, err, permissionDenied)
	}
}

func TestAPIKeysChecks(t *testing.T) {
	tenant := testdb.NewTenant(t)
	unique := func() []byte {
		h := hash32(3)
		copy(h, newID(t).String())
		return h
	}
	tests := map[string]struct {
		hash   []byte
		scopes []string
		label  string
		code   string
	}{
		"hash not 32 bytes": {[]byte{1, 2, 3}, []string{"ledger:read"}, "l", checkViolation},
		"no scopes":         {unique(), []string{}, "l", checkViolation},
		"unknown scope":     {unique(), []string{"ledger:admin"}, "l", checkViolation},
		"empty label":       {unique(), []string{"ledger:read"}, "", checkViolation},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			wantCode(t, insertKey(t, tenant, tt.hash, tt.scopes, tt.label), tt.code)
		})
	}

	t.Run("duplicate hash", func(t *testing.T) {
		h := unique()
		if err := insertKey(t, tenant, h, []string{"ledger:read"}, "l"); err != nil {
			t.Fatal(err)
		}
		wantCode(t, insertKey(t, tenant, h, []string{"ledger:read"}, "l"), "23505")
	})
	t.Run("unknown tenant", func(t *testing.T) {
		wantCode(t, insertKey(t, newID(t), unique(), []string{"ledger:read"}, "l"), foreignKeyViolation)
	})
}
