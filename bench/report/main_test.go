package main

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const header = "strategy,workload,clients,run,mode,variant,target_rate,achieved_rate,p50_ms,p99_ms,p999_ms,max_ms,error_rate,entries,retries,verify,status,reason,dropped,lock_wait_mean_ms,cpu_postgres,cpu_bahi,cpu_k6\n"

// matrix returns the rows of a complete benchmark. The numbers are invented
// and simple: run n of a cell has n times the values of run 1.
func matrix() []string {
	var rows []string
	for _, mode := range modes {
		eachCell(mode, func(c cell) {
			for n := 1; n <= runsPerCell; n++ {
				rows = append(rows, csvRow(c, n))
			}
		})
	}
	return rows
}

func csvRow(c cell, n int) string {
	target, dropped, wait := "", "", ""
	if c.mode == "open" {
		target, dropped = "700", "5"
	}
	if c.strategy == "lock" {
		wait = "1.5"
	}
	return fmt.Sprintf("%s,%s,%d,%d,%s,%s,%s,%d,%d,%d,%d,%d,0,%d,serialization=%d;deadlock=0,0,ok,,%s,%s,2.5,1.25,0.5\n",
		c.strategy, c.workload, c.clients, n, c.mode, c.variant, target, 1000*n, 2*n, 20*n, 200*n, 300*n, 60000*n, 120*n, dropped, wait)
}

// benchmark writes the raw data into a new directory.
func benchmark(t *testing.T, rows []string) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "summary.csv", header+strings.Join(rows, ""))
	write(t, dir, "environment.json", `{"postgres": {"version": "16.4", "shared_buffers": "128MB"}, "ram_bytes": 16000000000, "cpu": "Test | CPU", "wsl": ""}`)
	return dir
}

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func generated(t *testing.T, dir string) map[string]string {
	t.Helper()
	files, err := generate(dir)
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	for _, f := range files {
		texts[f.name] = string(f.data)
	}
	return texts
}

func contains(t *testing.T, text string, lines ...string) {
	t.Helper()
	for _, l := range lines {
		if !strings.Contains(text, l) {
			t.Errorf("missing: %s", l)
		}
	}
}

// The committed reports must be what the committed raw data gives, byte for
// byte. Nobody can change a number in a table, or a run in the data, without
// the other.
func TestCommittedReports(t *testing.T) {
	reports, err := filepath.Glob("../../docs/benchmarks/*/report.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range reports {
		dir := filepath.Dir(path)
		t.Run(filepath.Base(dir), func(t *testing.T) {
			for name, want := range generated(t, dir) {
				got, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // G304: a path in this repository
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != want {
					t.Errorf("%s is out of date; run make bench-report BENCH_DIR=docs/benchmarks/%s", name, filepath.Base(dir))
				}
			}
		})
	}
}

func TestCompleteMatrix(t *testing.T) {
	report := generated(t, benchmark(t, matrix()))["report.md"]
	contains(t, report,
		// Median and range; 120 retries for 60,000 entries are 2 for 1,000.
		"| W1 | 64 | lock | 2,000 (1,000–3,000) | 4.00 (2.00–6.00) | 40.0 (20.0–60.0) | 0% | 2.0 | 3 of 3 |",
		"| W2 | 16 | serializable | 700 | 2,000 (1,000–3,000) | 4.00 (2.00–6.00) | 40.0 (20.0–60.0) | 400 (200–600) | 600 (300–900) | 0% | 5 | 2.0 | 3 of 3 |",
		"| W2 | 16 | lock | 1.50 | 2.50 | 1.25 | 0.50 | 3 of 3 |",
		"| W2 | 16 | serializable | – | 2.50 | 1.25 | 0.50 | 3 of 3 |",
		"| W1 | 1 | lock | open | with | 2 | 700 | 2,000 | 4.00 | 40.0 | 400 | 600 | 0% | 240 serialization, 0 deadlock | 0 | ok |",
		"| postgres.shared_buffers | 128MB |", "| ram_bytes | 16000000000 |", `| cpu | Test \| CPU |`, "| wsl | not recorded |")
	if strings.Contains(report, "not run**") {
		t.Error("a complete matrix has a cell that is not run")
	}
}

// Writing the report twice, or from the same rows in another order, changes
// nothing.
func TestSameBytes(t *testing.T) {
	rows := matrix()
	dir := benchmark(t, rows)
	first := generated(t, dir)
	if err := writeReport(dir); err != nil {
		t.Fatal(err)
	}
	rand.New(rand.NewPCG(1, 2)).Shuffle(len(rows), func(i, j int) { rows[i], rows[j] = rows[j], rows[i] }) //nolint:gosec // G404: a test order
	write(t, dir, "summary.csv", header+strings.Join(rows, ""))
	for name, text := range generated(t, dir) {
		if text != first[name] {
			t.Errorf("%s differs", name)
		}
	}
}

func TestOwnerTextIsKept(t *testing.T) {
	dir := benchmark(t, matrix())
	if err := writeReport(dir); err != nil {
		t.Fatal(err)
	}
	report := generated(t, dir)["report.md"]
	written := strings.Replace(report, "## Analysis\n", "## Analysis\n\nWritten by the owner.\n", 1)
	write(t, dir, "report.md", written)
	write(t, dir, "summary.csv", header+matrix()[0])
	got := generated(t, dir)["report.md"]
	contains(t, got, "## Analysis\n\nWritten by the owner.\n", "**not run**")
	if got == written {
		t.Error("the generated parts did not change with the data")
	}

	write(t, dir, "report.md", strings.Replace(written, "<!-- end: results -->", "", 1))
	if _, err := generate(dir); err == nil {
		t.Error("a report without an end marker was accepted")
	}
}

// Failed and missing runs must be visible, and must not move a median.
func TestFailedRuns(t *testing.T) {
	rows := matrix()
	replace := func(old, with string) {
		t.Helper()
		for i := range rows {
			if rows[i] == old {
				rows[i] = with
				return
			}
		}
		t.Fatalf("no row %s", old)
	}
	lock := func(clients int) cell { return cell{"lock", "w1", clients, "closed", "default"} }
	replace(csvRow(lock(1), 3), "lock,w1,1,3,closed,default,,900000,1,1,1,1,0,1,,2,ok,,,,,,\n")
	replace(csvRow(lock(16), 1), "lock,w1,16,1,closed,default,,,,,,,,,,,failed,Postgres stopped | mid-run,,,,,\n")
	replace(csvRow(lock(64), 1), "")
	replace(csvRow(lock(64), 2), "")
	replace(csvRow(lock(64), 3), "")

	files := generated(t, benchmark(t, rows))
	contains(t, files["report.md"],
		"| W1 | 1 | lock | 1,500 (1,000–2,000) | 3.00 (2.00–4.00) | 30.0 (20.0–40.0) | 0% | 2.0 | **2 of 3** |",
		"| 900,000 | 1.00 | 1.00 | 1.00 | 1.00 | 0% | – | 2 | **failed:** bahi verify found violations |",
		"| W1 | 16 | lock | closed | with | 1 | – | – | – | – | – | – | – | – | – | **failed:** Postgres stopped \\| mid-run |",
		"| W1 | 64 | lock | – | – | – | – | – | **not run** |")
	if strings.Contains(files["throughput.svg"], ">900,000<") {
		t.Error("a failed run set the scale of the chart")
	}
}

func TestChecksTable(t *testing.T) {
	c := cell{"lock", "w1", 64, "closed", "nochecks"}
	rows := append(matrix(), csvRow(c, 1))
	contains(t, generated(t, benchmark(t, rows))["report.md"],
		"| W1 | 64 | lock | closed | with | 2,000 (1,000–3,000) |",
		"| W1 | 64 | lock | closed | without | 1,000 | 2.00 | 20.0 | **1 of 3** |")
	contains(t, generated(t, benchmark(t, matrix()))["report.md"], "**Not run.**")
}

func TestRejectedRows(t *testing.T) {
	good := csvRow(cell{"lock", "w1", 1, "open", "default"}, 1)
	for name, c := range map[string]struct{ text, want string }{
		"empty file":       {"", "empty"},
		"missing column":   {"strategy,workload\n", "column clients is missing"},
		"same run twice":   {header + good + good, "there twice"},
		"unknown strategy": {header + strings.Replace(good, "lock", "optimistic", 1), "strategy is"},
		"not a number":     {header + strings.Replace(good, "1000", "NaN", 1), "achieved_rate"},
		"percent as error": {header + strings.Replace(good, ",0,60000", ",5,60000", 1), "fraction"},
		"no target":        {header + strings.Replace(good, "700", "", 1), "target_rate is empty"},
		"no latency":       {header + strings.Replace(good, ",20,", ",,", 1), "p99_ms is empty"},
		"failed, no why":   {header + strings.Replace(good, ",ok,", ",failed,", 1), "needs a reason"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := parseRuns(strings.NewReader(c.text))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("got %v, want an error with %q", err, c.want)
			}
		})
	}
}

// The charts are written by hand, so check that they are XML, with and
// without data.
func TestChartsAreXML(t *testing.T) {
	for name, rows := range map[string][]string{"complete": matrix(), "empty": nil} {
		for file, text := range generated(t, benchmark(t, rows)) {
			if filepath.Ext(file) != ".svg" {
				continue
			}
			d := xml.NewDecoder(bytes.NewReader([]byte(text)))
			for {
				if _, err := d.Token(); errors.Is(err, io.EOF) {
					break
				} else if err != nil {
					t.Fatalf("%s, %s: %v", name, file, err)
				}
			}
			if strings.Contains(text, "NaN") || strings.Contains(text, "Inf") {
				t.Errorf("%s, %s: a coordinate is not a number", name, file)
			}
		}
	}
}
