package store

import (
	"bufio"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// W1-05 definition of done: no code outside InTenantTx opens a transaction
// or runs a statement on the pool directly, because that would skip the
// tenant setting. This is a plain text search over the repository's
// non-test Go files, so it is a tripwire, not a proof: it looks for a call
// on anything whose name contains "pool" (pool.Begin, s.pool.Exec,
// appPool.Query, ...) and for sqlc's db.New handed a pool.
//
// Test files may use the pool directly; the attack suite needs to.

// poolCall matches a direct database call on a pool-named receiver.
var poolCall = regexp.MustCompile(
	`(?i)\w*pool\w*\.(Begin|BeginTx|BeginFunc|BeginTxFunc|Exec|Query|QueryRow|SendBatch|CopyFrom|Acquire|AcquireFunc)\(` +
		`|\bdb\.New\(\s*[\w.]*[pP]ool`)

// allowedPoolCalls lists the lines that may match, by file and trimmed text.
var allowedPoolCalls = map[string][]string{
	// The one place a connection is taken. Its two callers are checked by
	// TestOnlyTwoCallersOfAcquire.
	"internal/store/store.go": {
		"conn, err := s.pool.Acquire(waitCtx)",
	},
}

// exemptDirs are not application code: the test harness creates tenants as
// bahi_owner, outside row-level security, on purpose.
var exemptDirs = []string{"internal/testdb"}

func TestOnlyInTenantTxUsesThePool(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("repository root not found at %s: %v", root, err)
	}

	seen := map[string]bool{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if strings.HasPrefix(d.Name(), ".") && rel != "." || d.Name() == "bin" {
				return filepath.SkipDir
			}
			for _, dir := range exemptDirs {
				if rel == dir {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		for _, line := range matchingLines(t, path) {
			key := rel + ": " + line
			if slices.Contains(allowedPoolCalls[rel], line) {
				seen[key] = true
				continue
			}
			t.Errorf("%s: direct pool call outside InTenantTx: %s", rel, line)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// An allow-list entry that no longer matches anything is stale, which
	// also proves the pattern still finds the real call.
	for file, lines := range allowedPoolCalls {
		for _, line := range lines {
			if !seen[file+": "+line] {
				t.Errorf("allow-listed line not found in %s: %s", file, line)
			}
		}
	}
}

// acquire hands out a connection with no tenant on it, so only two functions
// may call it: inTenantTx, which sets the tenant, and the API key lookup,
// which runs before the tenant is known (W2-01; api_keys has no RLS and
// bahi_app may only SELECT it).
func TestOnlyTwoCallersOfAcquire(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f) // #nosec G304 -- a file of this package
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(src), "s.acquire("); n > 0 {
			got[f] = n
		}
	}
	if want := map[string]int{"store.go": 1, "apikeys.go": 1}; !maps.Equal(got, want) {
		t.Errorf("calls of acquire by file: %v, want %v", got, want)
	}
}

// The pattern catches the shapes it is meant to and ignores transactions.
func TestPoolCallPattern(t *testing.T) {
	for _, line := range []string{
		`tx, err := pool.Begin(ctx)`,
		`s.pool.Exec(ctx, "select 1")`,
		`rows, err := appPool.Query(ctx, q)`,
		`q := db.New(s.pool)`,
		`q := db.New(pool)`,
	} {
		if !poolCall.MatchString(line) {
			t.Errorf("not matched: %s", line)
		}
	}
	for _, line := range []string{
		`tx.Exec(ctx, "select 1")`,
		`q := db.New(tx)`,
		`return s.InTenantTx(ctx, id, fn)`,
	} {
		if poolCall.MatchString(line) {
			t.Errorf("matched but should not: %s", line)
		}
	}
}

func matchingLines(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path) // #nosec G304 -- paths come from walking the repository
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "//") {
			continue
		}
		if poolCall.MatchString(line) {
			out = append(out, line)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
