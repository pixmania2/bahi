package main

import (
	"bytes"
	"net/url"
	"testing"
)

func TestOwnerURL(t *testing.T) {
	got, err := ownerURL("postgres://money:money@localhost:5433/money?sslmode=disable", "p@ss word")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	pw, _ := u.User.Password()
	if u.User.Username() != "bahi_owner" || pw != "p@ss word" {
		t.Errorf("user = %q / %q, want bahi_owner / p@ss word", u.User.Username(), pw)
	}
	if u.Host != "localhost:5433" || u.Path != "/money" || u.RawQuery != "sslmode=disable" {
		t.Errorf("host, path or query changed: %s", got)
	}
}

func TestOwnerURLErrors(t *testing.T) {
	cases := []struct{ name, url, pw string }{
		{"no url", "", "x"},
		{"no password", "postgres://h/db", ""},
		{"keyword form", "host=localhost user=money", "x"},
		{"wrong scheme", "mysql://h/db", "x"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := ownerURL(c.url, c.pw); err == nil {
				t.Error("want an error")
			}
		})
	}
}

func TestRunUsageError(t *testing.T) {
	var out, errOut bytes.Buffer
	env := func(string) string { return "" }
	if code := run(env, &out, &errOut); code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if errOut.Len() == 0 {
		t.Error("want a message on stderr")
	}
}
