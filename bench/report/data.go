package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
)

// The benchmark matrix (design §14). A cell of the matrix without rows in
// summary.csv is shown as not run, so a missing measurement cannot go
// unnoticed.
var (
	strategies = []string{"lock", "serializable"}
	workloads  = []string{"w1", "w2"}
	clients    = []int{1, 16, 64}
	modes      = []string{"closed", "open"}
	variants   = []string{"default", "nochecks"}
)

const runsPerCell = 3

// cell is one combination of the matrix. It is comparable, so it can be a
// map key.
type cell struct {
	strategy string
	workload string
	clients  int
	mode     string // closed finds the saturation rate, open measures latency
	variant  string // nochecks: without the balance trigger and the CHECKs
}

// run is one row of summary.csv.
type run struct {
	cell
	number int

	// A value that was not measured is NaN. It is printed as a dash, never as
	// zero.
	targetRate, achievedRate float64 // entries per second
	p50, p99, p999, max      float64 // milliseconds
	errorRate                float64 // 0 to 1
	entries                  float64 // posted in the measured window
	dropped                  float64 // open loop: requests that k6 could not start in time

	lockWait                      float64 // mean wait for the balance rows, milliseconds; only lock has it
	cpuPostgres, cpuBahi, cpuLoad float64 // cores, averaged over the window

	retries []retry // in the order of the file
	verify  string  // exit code of bahi verify, "" if it did not run
	failure string  // why the run does not count, "" for a clean run
}

type retry struct {
	reason string
	count  float64
}

// clean reports whether the run is a result. A run without a clean verify is
// not (design §9).
func (r run) clean() bool { return r.failure == "" }

// retriesPerThousand is the number of retries for every 1,000 entries posted.
func (r run) retriesPerThousand() float64 {
	if r.entries == 0 {
		return math.NaN()
	}
	total := 0.0
	for _, x := range r.retries {
		total += x.count
	}
	return 1000 * total / r.entries
}

// parseRuns reads summary.csv. Columns are found by name; unknown columns are
// ignored. It rejects anything it does not understand, because a wrong row
// would become a wrong number in the report.
func parseRuns(r io.Reader) ([]run, error) {
	rows, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("the file is empty")
	}
	column := map[string]int{}
	for i, name := range rows[0] {
		if _, ok := column[name]; ok {
			return nil, fmt.Errorf("column %s is there twice", name)
		}
		column[name] = i
	}
	for _, name := range []string{"strategy", "workload", "clients", "run", "mode", "variant", "target_rate", "achieved_rate",
		"p50_ms", "p99_ms", "p999_ms", "max_ms", "error_rate", "entries", "retries", "verify", "status", "reason",
		"dropped", "lock_wait_mean_ms", "cpu_postgres", "cpu_bahi", "cpu_k6"} {
		if _, ok := column[name]; !ok {
			return nil, fmt.Errorf("column %s is missing", name)
		}
	}

	type key struct {
		cell
		number int
	}
	seen := map[key]bool{}
	var runs []run
	for i, row := range rows[1:] {
		run, err := parseRun(func(name string) string { return strings.TrimSpace(row[column[name]]) })
		if err != nil {
			return nil, fmt.Errorf("run %d: %w", i+1, err)
		}
		k := key{run.cell, run.number}
		if seen[k] {
			return nil, fmt.Errorf("run %d: %s run %d is there twice", i+1, run.cell, run.number)
		}
		seen[k] = true
		runs = append(runs, run)
	}
	return runs, nil
}

func (c cell) String() string {
	return fmt.Sprintf("%s-%s-%d (%s, %s)", c.strategy, c.workload, c.clients, c.mode, c.variant)
}

func parseRun(field func(string) string) (run, error) {
	var r run
	var errs []error
	oneOf := func(name string, allowed []string) string {
		v := field(name)
		if !slices.Contains(allowed, v) {
			errs = append(errs, fmt.Errorf("%s is %q, not one of %s", name, v, strings.Join(allowed, ", ")))
		}
		return v
	}
	whole := func(name string) int {
		n, err := strconv.Atoi(field(name))
		if err != nil || n < 1 {
			errs = append(errs, fmt.Errorf("%s is %q, not a positive whole number", name, field(name)))
		}
		return n
	}
	number := func(name string) float64 {
		if field(name) == "" {
			return math.NaN()
		}
		v, err := parseNumber(field(name))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
		}
		return v
	}

	r.strategy = oneOf("strategy", strategies)
	r.workload = oneOf("workload", workloads)
	r.clients = whole("clients")
	r.number = whole("run")
	r.mode = oneOf("mode", modes)
	r.variant = oneOf("variant", variants)
	r.targetRate = number("target_rate")
	r.achievedRate = number("achieved_rate")
	r.p50, r.p99, r.p999, r.max = number("p50_ms"), number("p99_ms"), number("p999_ms"), number("max_ms")
	r.errorRate = number("error_rate")
	r.entries = number("entries")
	r.dropped = number("dropped")
	r.lockWait = number("lock_wait_mean_ms")
	r.cpuPostgres, r.cpuBahi, r.cpuLoad = number("cpu_postgres"), number("cpu_bahi"), number("cpu_k6")
	if r.errorRate > 1 {
		errs = append(errs, fmt.Errorf("error_rate is %v; it is a fraction from 0 to 1", r.errorRate))
	}
	for _, part := range strings.Split(field("retries"), ";") {
		if part == "" {
			continue
		}
		reason, count, _ := strings.Cut(part, "=")
		n, err := parseNumber(count)
		if err != nil {
			errs = append(errs, fmt.Errorf("retries: %w", err))
		}
		r.retries = append(r.retries, retry{reason, n})
	}

	r.verify = field("verify")
	switch status := oneOf("status", []string{"ok", "failed"}); {
	case status == "failed" && field("reason") == "":
		errs = append(errs, errors.New("a failed run needs a reason"))
	case status == "failed":
		r.failure = field("reason")
	case r.verify == "":
		r.failure = "bahi verify did not run"
	case r.verify == "1": // its exit codes: 0 clean, 1 error, 2 violations
		r.failure = "bahi verify could not check the ledger"
	case r.verify == "2":
		r.failure = "bahi verify found violations"
	case r.verify != "0":
		r.failure = "bahi verify exited with code " + r.verify
	default:
		// A clean run counts in a median, so its values must be there.
		for name, v := range map[string]float64{"achieved_rate": r.achievedRate, "p50_ms": r.p50, "p99_ms": r.p99,
			"p999_ms": r.p999, "max_ms": r.max, "error_rate": r.errorRate, "entries": r.entries} {
			if math.IsNaN(v) {
				errs = append(errs, fmt.Errorf("%s is empty in a run that did not fail", name))
			}
		}
		if r.mode == "open" && math.IsNaN(r.targetRate) {
			errs = append(errs, errors.New("target_rate is empty in an open-loop run"))
		}
	}
	return r, errors.Join(errs...)
}

// parseNumber accepts a finite number that is not negative. ParseFloat alone
// also accepts "NaN" and "Inf".
func parseNumber(s string) (float64, error) {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, fmt.Errorf("%q is not a number of zero or more", s)
	}
	return v, nil
}

// inCell returns the runs of a cell in the order of their numbers.
func inCell(runs []run, c cell) []run {
	var found []run
	for _, r := range runs {
		if r.cell == c {
			found = append(found, r)
		}
	}
	slices.SortFunc(found, func(a, b run) int { return a.number - b.number })
	return found
}

// spread is the median, the lowest and the highest value of a cell.
type spread struct{ median, min, max float64 }

// over computes the spread of one value over the clean runs. ok is false if
// no clean run has the value.
func over(runs []run, value func(run) float64) (s spread, ok bool) {
	var values []float64
	for _, r := range runs {
		if v := value(r); r.clean() && !math.IsNaN(v) {
			values = append(values, v)
		}
	}
	if len(values) == 0 {
		return spread{}, false
	}
	slices.Sort(values)
	n := len(values)
	return spread{(values[(n-1)/2] + values[n/2]) / 2, values[0], values[n-1]}, true
}
