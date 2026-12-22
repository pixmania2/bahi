package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// journalWrites are the generated queries that add to the journal or the
// close log. For each of them the order against a close matters.
var journalWrites = []string{"InsertEntry", "InsertEntryLines", "InsertPeriodClose"}

// W4-02 definition of done: every mutating store function goes through the
// ledger lock. ADR-0011 calls the lock a convention, and a write path that
// forgets it would silently break invariant 7.
//
// The test reads the source of this package and follows calls by name: each
// exported function from which a journal write can be reached must also reach
// lockLedger, or lockLedgerExclusive if it writes the close log. It cannot see
// the order of the two or a lock taken on only one branch, so it is a
// tripwire. The racing tests check the behaviour.
func TestJournalWritesTakeTheLedgerLock(t *testing.T) {
	calls := packageCalls(t)
	var writers []string
	for name := range calls {
		reached := reachable(calls, name)
		if !ast.IsExported(name) || !slices.ContainsFunc(journalWrites, func(w string) bool { return reached[w] }) {
			continue
		}
		writers = append(writers, name)
		lock := "lockLedger"
		if reached["InsertPeriodClose"] {
			lock = "lockLedgerExclusive"
		}
		if !reached[lock] {
			t.Errorf("%s writes to the journal without %s", name, lock)
		}
	}
	// Equality proves that the search still finds the real write paths. Add a
	// new one here once it takes the lock.
	slices.Sort(writers)
	if want := []string{"ClosePeriod", "CommitEntry", "PostEntry", "ReverseEntry", "VoidEntry"}; !slices.Equal(writers, want) {
		t.Errorf("exported functions that write to the journal: %q, want %q", writers, want)
	}
}

// packageCalls returns, for each function and method declared in this
// package's non-test files, the names of everything it calls.
func packageCalls(t *testing.T) map[string][]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	calls := map[string][]string{}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch f := call.Fun.(type) {
				case *ast.Ident: // post(...)
					calls[fn.Name.Name] = append(calls[fn.Name.Name], f.Name)
				case *ast.SelectorExpr: // q.InsertEntry(...)
					calls[fn.Name.Name] = append(calls[fn.Name.Name], f.Sel.Name)
				}
				return true
			})
		}
	}
	return calls
}

// reachable returns the names that start calls, directly or through others.
func reachable(calls map[string][]string, start string) map[string]bool {
	seen := map[string]bool{}
	todo := []string{start}
	for len(todo) > 0 {
		name := todo[0]
		todo = todo[1:]
		for _, called := range calls[name] {
			if !seen[called] {
				seen[called] = true
				todo = append(todo, called)
			}
		}
	}
	return seen
}
