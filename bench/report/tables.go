package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// resultTables is the "results" part: one row per cell of the matrix.
func resultTables(runs []run) string {
	var b strings.Builder
	fmt.Fprintf(&b, `Each value is the median of the clean runs of a cell, with the lowest and highest run in brackets. The
median is taken for each column on its own. A run is clean if it finished and `+"`bahi verify`"+` found nothing. The
"Clean runs" column counts them; "All runs" below lists every run, failed ones included.

### Throughput at saturation (closed loop)

![Throughput against clients for each strategy and workload](throughput.svg)

| Workload | Clients | Strategy | Entries/s | p50 ms | p99 ms | Errors | Retries per 1,000 entries | Clean runs |
|---|--:|---|--:|--:|--:|--:|--:|--:|
`)
	eachCell("closed", func(c cell) {
		row(&b, runs, c, achieved, p50, p99, errorRate, retryRate)
	})

	b.WriteString(`
### Latency at a fixed load (open loop)

![Latency percentiles of W2 for each strategy and number of clients](latency-w2.svg)

Each cell runs at a share of **its own** saturation rate, so the strategies are not under the same load. Read the
target rate together with the latency. An achieved rate below the target means that the cell did not keep up; "Dropped"
counts the requests that the load generator could not send in time. If it is not 0, the latency is too low. "Clients" names the closed-loop cell that the rate
comes from. It does not limit the connections here.

| Workload | Clients | Strategy | Target/s | Achieved/s | p50 ms | p99 ms | p99.9 ms | Max ms | Errors | Dropped | Retries per 1,000 entries | Clean runs |
|---|--:|---|--:|--:|--:|--:|--:|--:|--:|--:|--:|--:|
`)
	eachCell("open", func(c cell) {
		row(&b, runs, c, target, achieved, p50, p99, p999, maximum, errorRate, dropped, retryRate)
	})

	b.WriteString(`
### Lock wait and CPU at saturation (closed loop)

The lock wait is the mean time that a posting takes to lock its balance rows. Under SERIALIZABLE a posting waits inside
its update instead, which is not measured, so the two cannot be compared by this column. CPU is in cores, averaged over the measured window.

| Workload | Clients | Strategy | Lock wait ms | CPU PostgreSQL | CPU bahi | CPU k6 | Clean runs |
|---|--:|---|--:|--:|--:|--:|--:|
`)
	eachCell("closed", func(c cell) {
		row(&b, runs, c, lockWait, cpuPostgres, cpuBahi, cpuLoad)
	})

	b.WriteString("\n### With and without the balance trigger and the `CHECK` constraints\n\n")
	b.WriteString(checksTable(runs))
	return b.String()
}

// eachCell visits the default cells of one mode in the order of the tables.
func eachCell(mode string, visit func(cell)) {
	for _, w := range workloads {
		for _, n := range clients {
			for _, s := range strategies {
				visit(cell{strategy: s, workload: w, clients: n, mode: mode, variant: "default"})
			}
		}
	}
}

// metric is one column: how to read the value from a run and how to print it.
type metric struct {
	value  func(run) float64
	format func(float64) string
}

var (
	target    = metric{func(r run) float64 { return r.targetRate }, formatRate}
	achieved  = metric{func(r run) float64 { return r.achievedRate }, formatRate}
	p50       = metric{func(r run) float64 { return r.p50 }, formatSmall}
	p99       = metric{func(r run) float64 { return r.p99 }, formatSmall}
	p999      = metric{func(r run) float64 { return r.p999 }, formatSmall}
	maximum   = metric{func(r run) float64 { return r.max }, formatSmall}
	errorRate = metric{func(r run) float64 { return r.errorRate }, formatPercent}
	retryRate = metric{run.retriesPerThousand, formatRate}
	dropped   = metric{func(r run) float64 { return r.dropped }, formatCount}
	lockWait  = metric{func(r run) float64 { return r.lockWait }, formatSmall}

	cpuPostgres = metric{func(r run) float64 { return r.cpuPostgres }, formatSmall}
	cpuBahi     = metric{func(r run) float64 { return r.cpuBahi }, formatSmall}
	cpuLoad     = metric{func(r run) float64 { return r.cpuLoad }, formatSmall}
)

// row writes one line: the names of the cell, the metrics, the clean runs.
func row(b *strings.Builder, runs []run, c cell, metrics ...metric) {
	found := inCell(runs, c)
	fmt.Fprintf(b, "| %s | %d | %s |", strings.ToUpper(c.workload), c.clients, c.strategy)
	for _, m := range metrics {
		b.WriteString(" " + m.of(found) + " |")
	}
	b.WriteString(" " + cleanRuns(found) + " |\n")
}

// of prints the median and the range of the metric over the clean runs.
func (m metric) of(runs []run) string {
	s, ok := over(runs, m.value)
	if !ok {
		return "–"
	}
	median, low, high := m.format(s.median), m.format(s.min), m.format(s.max)
	if low == high {
		return median
	}
	return fmt.Sprintf("%s (%s–%s)", median, low, high)
}

func cleanRuns(runs []run) string {
	if len(runs) == 0 {
		return "**not run**"
	}
	n := 0
	for _, r := range runs {
		if r.clean() {
			n++
		}
	}
	// Three is what the method asks for, so fewer rows must be visible too.
	text := fmt.Sprintf("%d of %d", n, max(len(runs), runsPerCell))
	if n < runsPerCell {
		return "**" + text + "**"
	}
	return text
}

// checksTable compares the cells that ran without the database checks with
// the same cells as they are shipped.
func checksTable(runs []run) string {
	var b strings.Builder
	for _, mode := range modes {
		eachCell(mode, func(c cell) {
			without := c
			without.variant = "nochecks"
			if len(inCell(runs, without)) == 0 {
				return
			}
			for _, x := range []struct {
				name string
				cell cell
			}{{"with", c}, {"without", without}} {
				found := inCell(runs, x.cell)
				fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %s | %s | %s | %s |\n", strings.ToUpper(c.workload), c.clients,
					c.strategy, mode, x.name, achieved.of(found), p50.of(found), p99.of(found), cleanRuns(found))
			}
		})
	}
	if b.Len() == 0 {
		return "**Not run.**\n"
	}
	return "| Workload | Clients | Strategy | Loop | Checks | Entries/s | p50 ms | p99 ms | Clean runs |\n" +
		"|---|--:|---|---|---|--:|--:|--:|--:|\n" + b.String()
}

// runTable is the "runs" part: every run, failed ones included.
func runTable(runs []run) string {
	var b strings.Builder
	b.WriteString("| Workload | Clients | Strategy | Loop | Checks | Run | Target/s | Achieved/s | p50 ms | p99 ms | p99.9 ms | Max ms | Errors | Retries | `verify` | Result |\n" +
		"|---|--:|---|---|---|--:|--:|--:|--:|--:|--:|--:|--:|---|--:|---|\n")
	sorted := slices.Clone(runs)
	slices.SortStableFunc(sorted, func(a, b run) int {
		return slices.Compare(a.position(), b.position())
	})
	for _, r := range sorted {
		checks, result, verify := "with", "ok", r.verify
		if r.variant == "nochecks" {
			checks = "without"
		}
		if !r.clean() {
			result = "**failed:** " + escape(r.failure)
		}
		if verify == "" {
			verify = "–"
		}
		var retries []string
		for _, x := range r.retries {
			retries = append(retries, fmt.Sprintf("%s %s", formatCount(x.count), escape(x.reason)))
		}
		if len(retries) == 0 {
			retries = []string{"–"}
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %d |", strings.ToUpper(r.workload), r.clients, r.strategy, r.mode, checks, r.number)
		for _, m := range []metric{target, achieved, p50, p99, p999, maximum, errorRate} {
			b.WriteString(" " + m.format(m.value(r)) + " |")
		}
		fmt.Fprintf(&b, " %s | %s | %s |\n", strings.Join(retries, ", "), escape(verify), result)
	}
	return b.String()
}

// position orders the runs like the result tables.
func (r run) position() []int {
	return []int{slices.Index(modes, r.mode), slices.Index(variants, r.variant), slices.Index(workloads, r.workload),
		r.clients, slices.Index(strategies, r.strategy), r.number}
}

// environmentTable is the "environment" part. It prints whatever the harness
// recorded; a nested value gets a name such as postgres.shared_buffers.
func environmentTable(data []byte) (string, error) {
	// UseNumber keeps a number as it is written in the file. A float64 would
	// turn a large one into 1.6e+10.
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var env map[string]any
	if err := d.Decode(&env); err != nil {
		return "", err
	}
	if _, err := d.Token(); err != io.EOF {
		return "", fmt.Errorf("there is more after the first object")
	}
	var b strings.Builder
	b.WriteString("| Setting | Value |\n|---|---|\n")
	writeSettings(&b, "", env)
	return b.String(), nil
}

func writeSettings(b *strings.Builder, prefix string, settings map[string]any) {
	// Go visits a map in random order, so sort the keys.
	for _, k := range slices.Sorted(maps.Keys(settings)) {
		switch v := settings[k].(type) {
		case map[string]any:
			writeSettings(b, prefix+k+".", v)
		case []any:
			var items []string
			for _, x := range v {
				items = append(items, fmt.Sprint(x))
			}
			fmt.Fprintf(b, "| %s | %s |\n", escape(prefix+k), escape(strings.Join(items, ", ")))
		case nil:
			fmt.Fprintf(b, "| %s | not recorded |\n", escape(prefix+k))
		default:
			fmt.Fprintf(b, "| %s | %s |\n", escape(prefix+k), escape(fmt.Sprint(v)))
		}
	}
}

// escape keeps a text from the data inside its table cell.
func escape(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "|", "\\|", "`", "\\`", "*", "\\*").Replace(s)
}

func formatRate(v float64) string {
	switch {
	case math.IsNaN(v):
		return "–"
	case v == 0:
		return "0"
	case v < 100:
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	return formatCount(v)
}

// formatSmall prints about three digits, for milliseconds and cores.
func formatSmall(v float64) string {
	switch {
	case math.IsNaN(v):
		return "–"
	case v < 10:
		return strconv.FormatFloat(v, 'f', 2, 64)
	case v < 100:
		return strconv.FormatFloat(v, 'f', 1, 64)
	}
	return formatCount(v)
}

// formatPercent never rounds a small error rate down to zero.
func formatPercent(v float64) string {
	switch {
	case math.IsNaN(v):
		return "–"
	case v == 0:
		return "0%"
	case v < 0.0001:
		return "under 0.01%"
	}
	return strconv.FormatFloat(100*v, 'f', 2, 64) + "%"
}

// formatCount prints a whole number with commas: 12,345.
func formatCount(v float64) string {
	if math.IsNaN(v) {
		return "–"
	}
	s := strconv.FormatFloat(v, 'f', 0, 64)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}
