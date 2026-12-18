package money

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIntegerOnly fails if any Go file in this package (tests included) uses an
// identifier containing "float", such as float64, float32 or
// strconv.ParseFloat (ADR-0008: never floats).
//
// It walks the parsed syntax tree instead of grepping raw text, so comments
// and string literals (including the ones in this test) do not count, while
// every type name, function name and package selector does.
func TestIntegerOnly(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no Go files found; the test is running in the wrong directory")
	}
	fset := token.NewFileSet()
	for _, name := range files {
		src, err := os.ReadFile(name) // #nosec G304 -- names come from Glob on the package directory
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && strings.Contains(strings.ToLower(id.Name), "float") {
				t.Errorf("%s: identifier %q: money code must not use floats", fset.Position(id.Pos()), id.Name)
			}
			return true
		})
	}
}
