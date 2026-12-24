package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/testdb"
)

// M2-11: idempotency keys are kept for 7 days and then deleted. The purge
// covers every tenant, so these tests compare the keys that a tenant has left
// and not the total.

func connectAs(t *testing.T, role testdb.Role) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(context.Background(), testdb.URL(t, role))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// purge runs the purge with small pages, so that every test crosses pages.
func purge(t *testing.T) int64 {
	t.Helper()
	n, err := purgeKeys(context.Background(), connectAs(t, testdb.Maint), 2)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// age moves a key into the past, as if everything had happened that much
// earlier. -infinity, the mark of a released key, stays -infinity.
func (p poster) age(key string, by time.Duration) {
	p.t.Helper()
	tag, err := testdb.Pool(p.t, testdb.Superuser).Exec(context.Background(),
		`update idempotency_keys set created_at = created_at - $3::interval, lease_until = lease_until - $3::interval
		  where tenant_id = $1 and key = $2`, p.tenant, key, by)
	if err != nil || tag.RowsAffected() != 1 {
		p.t.Fatalf("age %s: %d rows, %v", key, tag.RowsAffected(), err)
	}
}

func (p poster) keys() []string {
	p.t.Helper()
	keys, err := pgx.CollectRows(mustRows(p.t,
		`select key from idempotency_keys where tenant_id = $1 order by key`, p.tenant), pgx.RowTo[string])
	if err != nil {
		p.t.Fatal(err)
	}
	return keys
}

// claimOnly claims a key as an attempt does whose process then dies.
func (p poster) claimOnly(key string) {
	p.t.Helper()
	if _, _, err := p.s.claim(context.Background(), p.idem(key)); err != nil {
		p.t.Fatal(err)
	}
}

// releaseKey leaves the key as a failed attempt does: unused again.
func (p poster) releaseKey(key string) {
	p.t.Helper()
	token, _, err := p.s.claim(context.Background(), p.idem(key))
	if err != nil {
		p.t.Fatal(err)
	}
	if err := p.s.release(context.Background(), p.idem(key), token); err != nil {
		p.t.Fatal(err)
	}
}

// A key is deleted once it is older than 7 days, whatever its state, and not
// before. Both tenants are covered by one run.
func TestPurgeKeepsKeysForSevenDays(t *testing.T) {
	const day = 24 * time.Hour
	for _, p := range []poster{newPoster(t, Config{}), newPoster(t, Config{})} {
		in := p.input(p.bank, p.sales, 100)
		for i, age := range []time.Duration{0, 6 * day, 7*day - time.Minute, 7*day + time.Minute, 8 * day, 400 * day} {
			for state, write := range map[string]func(string){
				"done":     func(k string) { p.mustPost(k, in) },
				"claimed":  p.claimOnly,
				"released": p.releaseKey,
			} {
				key := fmt.Sprintf("%s-%d", state, i)
				write(key)
				p.age(key, age)
			}
		}
		defer func() {
			want := []string{"claimed-0", "claimed-1", "claimed-2", "done-0", "done-1", "done-2", "released-0", "released-1", "released-2"}
			if got := p.keys(); !slices.Equal(got, want) {
				t.Errorf("keys left = %v, want %v", got, want)
			}
			// A kept key still replays its first answer.
			if resp := p.mustPost("done-2", in); !resp.Replayed {
				t.Error("a key younger than 7 days was not replayed")
			}
		}()
	}
	if n := purge(t); n < 18 {
		t.Errorf("purged %d keys, want at least 18", n)
	}
}

// A released key keeps its created_at when a new request claims it. That
// request is promised 7 days too, so the age counts from its claim.
func TestPurgeCountsFromTheLastClaim(t *testing.T) {
	p := newPoster(t, Config{})
	in := p.input(p.bank, p.sales, 100)
	p.releaseKey("k")
	p.age("k", 30*24*time.Hour)
	first := p.mustPost("k", in)

	purge(t)
	if again := p.mustPost("k", in); !again.Replayed || string(again.Body) != string(first.Body) {
		t.Errorf("retry after the purge = %+v, want the replay of %s", again, first.Body)
	}
	if n := p.entries(); n != 1 {
		t.Errorf("%d entries, want 1", n)
	}
}

// The purge meets an old key just as a request claims it. It waits, sees the
// new claim and leaves the key alone.
func TestPurgeSparesAKeyClaimedMeanwhile(t *testing.T) {
	p := newPoster(t, Config{})
	p.releaseKey("k")
	p.age("k", 30*24*time.Hour)
	_, commit := p.holdTx(`update idempotency_keys set lease_until = clock_timestamp() + interval '30 seconds' where key = 'k'`)

	conn := connectAs(t, testdb.Maint)
	done := make(chan error, 1)
	go func() {
		_, err := purgeKeys(context.Background(), conn, 2)
		done <- err
	}()
	waitBlocked(t, 1)
	commit()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := p.keys(); !slices.Equal(got, []string{"k"}) {
		t.Errorf("keys left = %v, want [k]", got)
	}
}

// After the purge the key is new again. The external reference still refuses
// a duplicate. That the invariants hold is tested in internal/verify.
func TestRetryAfterPurge(t *testing.T) {
	p := newPoster(t, Config{})
	in := p.input(p.bank, p.sales, 100)
	in.Entry.ExternalRef = ledger.ExternalRef{System: "shop", ID: "order-1"}
	p.mustPost("k", in)
	p.age("k", 8*24*time.Hour)
	purge(t)
	if got := p.keys(); len(got) != 0 {
		t.Fatalf("keys left = %v, want none", got)
	}

	var duplicate *DuplicateExternalRefError
	if _, err := p.post("k", in); !errors.As(err, &duplicate) {
		t.Errorf("late retry: %v, want DuplicateExternalRefError", err)
	}
	if n := p.entries(); n != 1 {
		t.Errorf("%d entries, want 1", n)
	}
}

// As a role that row-level security applies to, the purge would find no key
// and report success. It refuses instead.
func TestPurgeRefusesOtherRoles(t *testing.T) {
	for _, role := range []testdb.Role{testdb.Owner, testdb.App} {
		if _, err := PurgeKeys(context.Background(), connectAs(t, role)); !errors.Is(err, ErrPurgeRole) {
			t.Errorf("as %s: %v, want ErrPurgeRole", role, err)
		}
	}
}
