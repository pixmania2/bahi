// Command bahi-migrate applies the goose migrations as bahi_owner. It is the
// second half of `make migrate`; the first half runs deploy/bootstrap.sql
// with psql to create the roles.
//
// It reads two environment variables:
//
//	BAHI_DATABASE_URL    a URL for the target database (any user; the
//	                     platform compose default connects as the superuser)
//	BAHI_OWNER_PASSWORD  bahi_owner's password, as set by bootstrap.sql
//
// It connects to the same host and database as BAHI_DATABASE_URL but as
// bahi_owner, so every table it creates is owned by bahi_owner (design §11).
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"time"

	"github.com/pixmania2/bahi/internal/dbmigrate"
)

func main() {
	os.Exit(run(os.Getenv, os.Stdout, os.Stderr))
}

// run holds main's logic; getenv is a parameter so tests can supply their
// own environment.
func run(getenv func(string) string, stdout, stderr io.Writer) int {
	ownerURL, err := ownerURL(getenv("BAHI_DATABASE_URL"), getenv("BAHI_OWNER_PASSWORD"))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bahi-migrate: %v\n", err)
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	n, err := dbmigrate.Up(ctx, ownerURL)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bahi-migrate: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "bahi-migrate: applied %d migration(s)\n", n)
	return 0
}

// ownerURL returns databaseURL with its user and password replaced by
// bahi_owner's. Only URL-form connection strings are supported, not the
// "host=... user=..." keyword form.
func ownerURL(databaseURL, ownerPassword string) (string, error) {
	if databaseURL == "" {
		return "", errors.New("BAHI_DATABASE_URL is not set")
	}
	if ownerPassword == "" {
		return "", errors.New("BAHI_OWNER_PASSWORD is not set")
	}
	u, err := url.Parse(databaseURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		// Do not echo the URL: it may contain a password.
		return "", errors.New("BAHI_DATABASE_URL must be a postgres:// URL")
	}
	u.User = url.UserPassword("bahi_owner", ownerPassword)
	return u.String(), nil
}
