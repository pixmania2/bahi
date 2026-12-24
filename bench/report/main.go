// Command report writes the results of a benchmark report (docs/design.md
// §14) from its raw data, so that no number in a report is typed by hand.
//
//	go run ./bench/report docs/benchmarks/<date>-m1
//
// It reads summary.csv and environment.json in that directory and writes two
// charts and the generated parts of report.md. A generated part stands
// between two marker comments. Everything outside the markers belongs to the
// people who write the report and is never changed. If report.md does not
// exist yet, it is created from an outline with empty sections.
//
// The output depends on the input files only: there is no date, no random
// value and no map order in it. The same data gives the same bytes.
package main

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// outline is the report before anyone has written in it.
//
//go:embed outline.md
var outline []byte

func main() {
	if len(os.Args) != 2 || strings.HasPrefix(os.Args[1], "-") {
		fmt.Fprintln(os.Stderr, "usage: report <directory with summary.csv and environment.json>")
		os.Exit(1)
	}
	if err := writeReport(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "report:", err)
		os.Exit(1)
	}
}

// writeReport writes the generated files of one benchmark.
func writeReport(dir string) error {
	files, err := generate(dir)
	if err != nil {
		return err
	}
	for _, f := range files {
		// The report is published, so everyone may read it.
		if err := os.WriteFile(filepath.Join(dir, f.name), f.data, 0o644); err != nil { //nolint:gosec // G306: a public document
			return err
		}
	}
	return nil
}

// file is one generated file.
type file struct {
	name string
	data []byte
}

// generate returns the generated files without writing them, so that a test
// can compare them with the committed ones.
func generate(dir string) ([]file, error) {
	summary, err := os.ReadFile(filepath.Join(dir, "summary.csv")) //nolint:gosec // G304: the caller names the directory
	if err != nil {
		return nil, err
	}
	runs, err := parseRuns(bytes.NewReader(summary))
	if err != nil {
		return nil, fmt.Errorf("summary.csv: %w", err)
	}
	envJSON, err := os.ReadFile(filepath.Join(dir, "environment.json")) //nolint:gosec // G304: as above
	if err != nil {
		return nil, err
	}
	env, err := environmentTable(envJSON)
	if err != nil {
		return nil, fmt.Errorf("environment.json: %w", err)
	}

	report, err := os.ReadFile(filepath.Join(dir, "report.md")) //nolint:gosec // G304: as above
	if errors.Is(err, fs.ErrNotExist) {
		report, err = outline, nil
	}
	if err != nil {
		return nil, err
	}
	for _, part := range []struct{ name, text string }{
		{"environment", env},
		{"results", resultTables(runs)},
		{"runs", runTable(runs)},
	} {
		if report, err = replacePart(report, part.name, part.text); err != nil {
			return nil, fmt.Errorf("report.md: %w", err)
		}
	}
	return []file{
		{"report.md", report},
		{"throughput.svg", throughputChart(runs)},
		{"latency-w2.svg", latencyChart(runs)},
	}, nil
}

// replacePart puts text between the two markers of the named part.
func replacePart(report []byte, name, text string) ([]byte, error) {
	begin := []byte("<!-- generated: " + name + " -->\n")
	end := []byte("<!-- end: " + name + " -->")
	if bytes.Count(report, begin) != 1 || bytes.Count(report, end) != 1 {
		return nil, fmt.Errorf("the markers of the part %q must be there once each", name)
	}
	i := bytes.Index(report, begin) + len(begin)
	j := bytes.Index(report, end)
	if j < i {
		return nil, fmt.Errorf("the end marker of the part %q is before its begin marker", name)
	}
	// slices of report share its memory, so build the result in a new buffer.
	var out bytes.Buffer
	out.Write(report[:i])
	out.WriteString("\n" + text + "\n")
	out.Write(report[j:])
	return out.Bytes(), nil
}
