package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/pixmania2/bahi/internal/dbmigrate"
)

// The two databases of the harness. They are on the same server as the
// normal one, which the harness never changes, and are dropped at the end.
const (
	templateDB = "bahi_bench_template" // seeded once
	runDB      = "bahi_bench_run"      // a fresh copy for each run
)

// poolSize is the number of database connections of `bahi serve`: one for
// each of the 64 clients, in every cell. With pgx's default (the number of
// CPUs) most clients would wait for a connection inside the service, and the
// two strategies would hardly meet in the database.
const poolSize = 64

// databases creates and removes the databases of the harness.
type databases struct {
	base      *url.URL // superuser, normal database
	passwords map[string]string
	super     *pgx.Conn
}

func openDatabases(ctx context.Context, getenv func(string) string) (*databases, error) {
	base, err := url.Parse(getenv("BAHI_DATABASE_URL"))
	if err != nil || base.Host == "" {
		return nil, errors.New("BAHI_DATABASE_URL must be a postgres:// URL of a superuser") // without the value: it has a password
	}
	d := &databases{base: base, passwords: map[string]string{
		"bahi_owner":  getenv("BAHI_OWNER_PASSWORD"),
		"bahi_app":    getenv("BAHI_APP_PASSWORD"),
		"bahi_verify": getenv("BAHI_VERIFY_PASSWORD"),
	}}
	if d.super, err = pgx.Connect(ctx, base.String()); err != nil {
		return nil, fmt.Errorf("%w\nIs the database up and migrated? Run: make up && make migrate", err)
	}
	return d, nil
}

// url returns the connection string of a role for one of the databases. Each
// param is "name=value", as in a query string.
func (d *databases) url(role, database string, params ...string) string {
	u := *d.base
	u.User, u.Path = url.UserPassword(role, d.passwords[role]), "/"+database
	q := u.Query()
	for _, p := range params {
		name, value, _ := strings.Cut(p, "=")
		q.Set(name, value)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (d *databases) exec(ctx context.Context, statements ...string) error {
	for _, s := range statements {
		if _, err := d.super.Exec(ctx, s); err != nil {
			return fmt.Errorf("%s: %w", s, err)
		}
	}
	return nil
}

// createTemplate makes an empty database with the current schema. bahi_owner
// owns it, so it may create tables there; the roles exist since make migrate.
func (d *databases) createTemplate(ctx context.Context) error {
	if err := d.exec(ctx, "drop database if exists "+runDB+" with (force)",
		"drop database if exists "+templateDB+" with (force)",
		"create database "+templateDB+" owner bahi_owner"); err != nil {
		return err
	}
	_, err := dbmigrate.Up(ctx, d.url("bahi_owner", templateDB))
	return err
}

// finishTemplate cleans up after the seeding and collects table statistics,
// which CREATE DATABASE copies. Without them PostgreSQL may read the whole
// entries table to find one row, and under SERIALIZABLE that makes unrelated
// postings conflict (spec W5-04, section 5).
func (d *databases) finishTemplate(ctx context.Context) error {
	u := *d.base
	u.Path = "/" + templateDB
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		return err
	}
	_, err = conn.Exec(ctx, "vacuum (freeze, analyze)")
	return errors.Join(err, conn.Close(ctx)) // CREATE DATABASE needs the template unused
}

// reset replaces the run's database with a copy of the template. The
// checkpoint writes the copy to disk now and not during the measurement.
func (d *databases) reset(ctx context.Context, variant string) error {
	if err := d.exec(ctx, "drop database if exists "+runDB+" with (force)",
		"create database "+runDB+" template "+templateDB+" owner bahi_owner"); err != nil {
		return err
	}
	if variant == noChecks {
		if err := d.dropChecks(ctx); err != nil {
			return err
		}
	}
	return d.exec(ctx, "checkpoint")
}

func (d *databases) dropChecks(ctx context.Context) error {
	conn, err := pgx.Connect(ctx, d.url("bahi_owner", runDB))
	if err != nil {
		return err
	}
	for _, s := range []string{
		"drop trigger entries_check_lines on entries",
		"alter table account_balances drop constraint account_balances_limit_debits, drop constraint account_balances_limit_credits",
	} {
		if _, err := conn.Exec(ctx, s); err != nil {
			return errors.Join(fmt.Errorf("%s: %w", s, err), conn.Close(ctx))
		}
	}
	return conn.Close(ctx)
}

// close drops both databases. It connects again if the server went away in
// the meantime. If that fails too, the next call of the harness drops them.
func (d *databases) close(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if d.super.IsClosed() {
		conn, err := pgx.Connect(ctx, d.base.String())
		if err != nil {
			return
		}
		d.super = conn
	}
	_ = d.exec(ctx, "drop database if exists "+runDB+" with (force)", "drop database if exists "+templateDB+" with (force)")
	_ = d.super.Close(ctx)
}
