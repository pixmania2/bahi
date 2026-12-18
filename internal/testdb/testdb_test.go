package testdb

import (
	"context"
	"os"
	"testing"

	"github.com/pixmania2/bahi/internal/dbmigrate"
)

func TestMain(m *testing.M) { os.Exit(Start(m)) }

// Acceptance: a pool for bahi_app really logs in as bahi_app.
func TestAppConnectsAsItself(t *testing.T) {
	var user string
	err := Pool(t, App).QueryRow(context.Background(), "select current_user").Scan(&user)
	if err != nil {
		t.Fatal(err)
	}
	if user != string(App) {
		t.Errorf("current_user = %q, want %q", user, App)
	}
}

// Every role can log in, and each pool is that role.
func TestEveryRoleConnects(t *testing.T) {
	for _, r := range Roles {
		t.Run(string(r), func(t *testing.T) {
			var user string
			if err := Pool(t, r).QueryRow(context.Background(), "select current_user").Scan(&user); err != nil {
				t.Fatal(err)
			}
			if user != string(r) {
				t.Errorf("current_user = %q, want %q", user, r)
			}
		})
	}
}

// Acceptance: bahi_app is neither superuser nor BYPASSRLS. Also checks the
// attributes bootstrap.sql gives the other roles (design §11).
func TestRoleAttributes(t *testing.T) {
	want := map[Role]bool{ // role -> should bypass RLS
		Owner: false, App: false, Relay: false, Maint: true, Verify: true,
	}
	for _, r := range Roles {
		t.Run(string(r), func(t *testing.T) {
			var super, bypass, login, createRole, createDB bool
			err := Pool(t, Owner).QueryRow(context.Background(),
				`select rolsuper, rolbypassrls, rolcanlogin, rolcreaterole, rolcreatedb
				   from pg_roles where rolname = $1`, string(r)).
				Scan(&super, &bypass, &login, &createRole, &createDB)
			if err != nil {
				t.Fatal(err)
			}
			if super || createRole || createDB {
				t.Errorf("superuser=%v createrole=%v createdb=%v, want all false", super, createRole, createDB)
			}
			if !login {
				t.Error("cannot log in")
			}
			if bypass != want[r] {
				t.Errorf("bypassrls = %v, want %v", bypass, want[r])
			}
		})
	}
}

// bootstrap.sql and the migrations can run again on a set-up database
// without error and without changing anything.
func TestSetupIsIdempotent(t *testing.T) {
	if testing.Short() {
		t.Skip("needs the database")
	}
	ctx := context.Background()
	if err := runBootstrap(ctx, dbName); err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}
	n, err := dbmigrate.Up(ctx, roleURLs[Owner])
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if n != 0 {
		t.Errorf("second migrate applied %d migrations, want 0", n)
	}
	// Roles still log in with the same passwords after the re-run.
	var user string
	if err := Pool(t, App).QueryRow(ctx, "select current_user").Scan(&user); err != nil {
		t.Fatal(err)
	}
}

// Migrations run as bahi_owner, so bahi_owner owns goose's version table.
func TestOwnerOwnsMigrationTable(t *testing.T) {
	var owner string
	err := Pool(t, Owner).QueryRow(context.Background(),
		`select tableowner from pg_tables where schemaname = 'public' and tablename = 'goose_db_version'`).
		Scan(&owner)
	if err != nil {
		t.Fatal(err)
	}
	if owner != string(Owner) {
		t.Errorf("goose_db_version owner = %q, want %q", owner, Owner)
	}
}
