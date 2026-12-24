package main

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"
)

const (
	statusOK     = "ok"
	statusFailed = "failed"
)

// result is one file in runs/. All rates, latencies and counts are of the
// measured window. If Measured is false, the run broke off and they mean
// nothing.
type result struct {
	oneRun
	StartedAt time.Time `json:"started_at"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
	Measured  bool      `json:"measured"`

	Entries      int64   `json:"entries"`       // answered 201
	GaveUp       int64   `json:"gave_up"`       // answered 503 retry-exhausted
	Dropped      int64   `json:"dropped"`       // open only: due, but no user was free to send it
	AchievedRate float64 `json:"achieved_rate"` // Entries per second
	Latency      latency `json:"latency_ms"`    // of every answer

	// Nil if the service sent no metrics.
	Retries   map[string]int64     `json:"retries"`
	LockWaits map[string]histogram `json:"lock_waits,omitempty"`
	CPU       cpu                  `json:"cpu_cores"`
	Clock     *clockCheck          `json:"clock,omitempty"` // nil if k6 did not run

	Verify       *int            `json:"verify"` // exit code of `bahi verify`
	VerifyReport json.RawMessage `json:"verify_report,omitempty"`
	K6           json.RawMessage `json:"k6,omitempty"` // k6's metrics, as it wrote them
}

type latency struct {
	P50  float64 `json:"p50"`
	P99  float64 `json:"p99"`
	P999 float64 `json:"p999"`
	Max  float64 `json:"max"`
}

// cpu is the average number of cores in use. Nil means not measured.
type cpu struct {
	Postgres *float64 `json:"postgres"`
	Bahi     *float64 `json:"bahi"`
	K6       *float64 `json:"k6"`
}

// fail marks the run as failed and adds a reason.
func (r *result) fail(reason string) {
	r.Status = statusFailed
	if r.Reason != "" {
		reason = r.Reason + "; " + reason
	}
	r.Reason = reason
}

// k6Metric is one metric in k6's summary. The keys of Values depend on the
// metric, such as "count" or "p(99)".
type k6Metric struct {
	Values map[string]float64 `json:"values"`
}

// readSummary takes the numbers from k6's metrics and returns the window
// they belong to.
func (r *result) readSummary(raw json.RawMessage, duration time.Duration) (window, error) {
	var m map[string]k6Metric
	if err := json.Unmarshal(raw, &m); err != nil {
		return window{}, fmt.Errorf("read k6's summary: %w", err)
	}
	r.Entries = int64(m["entries"].Values["count"]) // no such metric: 0
	r.GaveUp = int64(m["gave_up"].Values["count"])
	if r.Entries == 0 {
		return window{}, errors.New("no entry was posted in the measured window")
	}
	r.AchievedRate = float64(r.Entries) / duration.Seconds()
	if r.Mode == modeOpen {
		// k6 counts the requests that it dropped, but over the warm-up too.
		// What is missing from the window is the other limit. It alone
		// would not do, because a request can be missing for other reasons.
		due := int64(math.Round(float64(r.TargetRate) * duration.Seconds()))
		missing := max(0, due-r.Entries-r.GaveUp)
		r.Dropped = min(missing, int64(m["dropped_iterations"].Values["count"]))
	}
	l := m["entry_latency"].Values
	r.Latency = latency{P50: l["med"], P99: l["p(99)"], P999: l["p(99.9)"], Max: l["max"]}
	r.Measured = true
	start := time.UnixMilli(int64(m["window_start_ms"].Values["value"]))
	return window{start, start.Add(duration)}, nil
}

// readMetrics takes the service's own counters for the window.
func (r *result) readMetrics(c *collector, w window) {
	m, ok := c.during(w)
	if !ok {
		r.fail("the service sent no metrics")
		return
	}
	r.Retries = map[string]int64{
		"serialization": m.counters["bahi_tx_retries_total/serialization"],
		"deadlock":      m.counters["bahi_tx_retries_total/deadlock"],
	}
	r.LockWaits = m.waits
}

// write adds the result to the directory: its own file, and summary.csv,
// which is made again from all files.
func (r *result) write(dir string) error {
	if r.Status == "" {
		r.Status = statusOK
	}
	if err := writeJSON(resultPath(dir, r.oneRun), r); err != nil {
		return err
	}
	return writeSummary(dir)
}

func resultPath(dir string, r oneRun) string { return filepath.Join(dir, "runs", r.id()+".json") }

// writeJSON writes the file under another name first, so that an interrupted
// write does not leave half a result.
func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(path, append(raw, '\n'))
}

func replaceFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", content, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

// readResults reads every result in the directory, in the order of the
// matrix.
func readResults(dir string) ([]*result, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "runs", "*.json"))
	if err != nil {
		return nil, err
	}
	var results []*result
	for _, path := range paths {
		raw, err := os.ReadFile(path) // #nosec G304 -- a file of the result directory
		if err != nil {
			return nil, err
		}
		var r result
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		results = append(results, &r)
	}
	slices.SortFunc(results, func(a, b *result) int {
		return cmp.Or(cmp.Compare(a.Mode, b.Mode), cmp.Compare(a.Workload, b.Workload), cmp.Compare(a.Clients, b.Clients),
			cmp.Compare(a.Variant, b.Variant), cmp.Compare(a.Strategy, b.Strategy), cmp.Compare(a.Run, b.Run))
	})
	return results, nil
}

// header is the first line of summary.csv. The report (issue W6-04) finds
// its columns by name.
var header = []string{
	"strategy", "workload", "clients", "run", "mode", "variant", "target_rate", "achieved_rate", "entries",
	"p50_ms", "p99_ms", "p999_ms", "max_ms", "error_rate", "retries", "verify", "status", "reason",
	"exhausted", "dropped", "lock_wait_mean_ms", "cpu_postgres", "cpu_bahi", "cpu_k6",
}

func writeSummary(dir string) error {
	results, err := readResults(dir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "summary.csv")
	f, err := os.CreateTemp(dir, "summary-*.tmp")
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	_ = w.Write(header) // the writer keeps its first error for Error
	for _, r := range results {
		_ = w.Write(r.row())
	}
	w.Flush()
	if err := errors.Join(w.Error(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// row returns the result as a line of summary.csv. What was not measured is
// empty, never 0.
func (r *result) row() []string {
	values := map[string]string{
		"strategy": r.Strategy, "workload": r.Workload, "clients": strconv.Itoa(r.Clients), "run": strconv.Itoa(r.Run),
		"mode": r.Mode, "variant": r.Variant, "status": r.Status, "reason": r.Reason,
	}
	if r.Verify != nil {
		values["verify"] = strconv.Itoa(*r.Verify)
	}
	if r.Mode == modeOpen {
		values["target_rate"] = strconv.Itoa(r.TargetRate)
	}
	if r.Measured {
		values["achieved_rate"] = decimal(r.AchievedRate)
		values["entries"] = strconv.FormatInt(r.Entries, 10)
		values["exhausted"] = strconv.FormatInt(r.GaveUp, 10)
		values["error_rate"] = strconv.FormatFloat(float64(r.GaveUp)/float64(r.GaveUp+r.Entries), 'f', 6, 64)
		values["p50_ms"], values["p99_ms"] = decimal(r.Latency.P50), decimal(r.Latency.P99)
		values["p999_ms"], values["max_ms"] = decimal(r.Latency.P999), decimal(r.Latency.Max)
		if r.Mode == modeOpen {
			values["dropped"] = strconv.FormatInt(r.Dropped, 10)
		}
		if r.Retries != nil {
			values["retries"] = fmt.Sprintf("serialization=%d;deadlock=%d", r.Retries["serialization"], r.Retries["deadlock"])
		}
		if wait := r.LockWaits["balances"]; wait.Count > 0 {
			values["lock_wait_mean_ms"] = decimal(wait.Sum / float64(wait.Count) * 1000)
		}
		for name, v := range map[string]*float64{"cpu_postgres": r.CPU.Postgres, "cpu_bahi": r.CPU.Bahi, "cpu_k6": r.CPU.K6} {
			if v != nil {
				values[name] = decimal(*v)
			}
		}
	}
	row := make([]string, len(header))
	for i, name := range header {
		row[i] = values[name]
	}
	return row
}

func decimal(v float64) string { return strconv.FormatFloat(v, 'f', 3, 64) }

// String is the line on the screen.
func (r *result) String() string {
	if !r.Measured {
		return "FAILED: " + r.Reason
	}
	s := fmt.Sprintf("%8.1f entries/s  p50 %.1f ms  p99 %.1f ms  gave up %d", r.AchievedRate, r.Latency.P50, r.Latency.P99, r.GaveUp)
	if r.Dropped > 0 {
		s += fmt.Sprintf("  dropped %d", r.Dropped)
	}
	if r.Status != statusOK {
		s += "  FAILED: " + r.Reason
	}
	return s
}
