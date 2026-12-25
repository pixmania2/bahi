package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pixmania2/bahi/internal/telemetry"
)

func TestMatrix(t *testing.T) {
	for mode, want := range map[string]int{modeClosed: 14, modeOpen: 12} {
		names := map[string]bool{}
		for _, c := range matrix(mode) {
			names[c.String()] = true
		}
		if len(names) != want {
			t.Errorf("%s: %d cells, want %d: %v", mode, len(names), want, slices.Sorted(maps.Keys(names)))
		}
		if names["lock-w1-64-nochecks"] != (mode == modeClosed) {
			t.Errorf("%s: the nochecks cells belong to closed only", mode)
		}
	}
	if _, err := selectCells(modeClosed, "lock-w3-1"); err == nil || !strings.Contains(err.Error(), "serializable-w2-64") {
		t.Errorf("err = %v, want one that lists the cells", err)
	}
}

func TestRunRejectsBadFlags(t *testing.T) {
	for _, args := range [][]string{
		{"-mode", "fast"}, {"-cell", "x"}, {"-runs", "0"}, {"-rate", "5"}, {"-name", "../x"}, {"-date", "today"}, {"extra"},
	} {
		if code := run(args, func(string) string { return "" }, io.Discard, io.Discard); code != 2 {
			t.Errorf("%v: exit code %d, want 2", args, code)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// A result is never measured again, a failed one included, and the open rate
// comes from the clean closed runs only.
func TestPlanAndOpenRate(t *testing.T) {
	c := config{mode: modeClosed, runs: 3, dir: t.TempDir()}
	w1 := cell{"lock", "w1", 16, defaultVariant}
	w2 := cell{"lock", "w2", 16, defaultVariant}

	var order []string
	for _, r := range plan(c, []cell{w1, w2}) {
		order = append(order, r.id())
	}
	want := []string{"lock-w1-16-closed-1", "lock-w2-16-closed-1", "lock-w1-16-closed-2", "lock-w2-16-closed-2", "lock-w1-16-closed-3", "lock-w2-16-closed-3"}
	if !slices.Equal(order, want) {
		t.Errorf("order %v, want %v", order, want)
	}

	if _, err := c.openRate(w1); err == nil {
		t.Error("a rate without a closed run")
	}
	for i, rate := range []float64{100, 200, 900} {
		r := &result{oneRun: oneRun{cell: w1, Mode: modeClosed, Run: i + 1}, Measured: true, AchievedRate: rate}
		if rate == 900 {
			r.fail("bahi verify found violations")
		}
		if err := r.write(c.dir); err != nil {
			t.Fatal(err)
		}
	}
	if todo := plan(c, []cell{w1}); len(todo) != 0 {
		t.Errorf("%d runs to do again, want 0", len(todo))
	}
	if rate, err := c.openRate(w1); err != nil || rate != 105 { // 70% of 150
		t.Errorf("rate = %d, %v, want 105", rate, err)
	}
}

func TestSummary(t *testing.T) {
	dir := t.TempDir()
	good := &result{oneRun: oneRun{cell: cell{"lock", "w2", 64, defaultVariant}, Mode: modeOpen, Run: 1, TargetRate: 100}}
	_, err := good.readSummary(json.RawMessage(`{
		"entries": {"values": {"count": 950}}, "gave_up": {"values": {"count": 10}},
		"dropped_iterations": {"values": {"count": 55}},
		"window_start_ms": {"values": {"value": 1000}},
		"entry_latency": {"values": {"med": 1.5, "p(99)": 9, "p(99.9)": 12.25, "max": 30}}}`), 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	good.Retries = map[string]int64{"serialization": 3}
	good.LockWaits = map[string]histogram{"balances": {Count: 4, Sum: 0.01}}
	good.CPU.Bahi = ptr(0.5)
	good.Verify = ptr(0)
	broken := &result{oneRun: oneRun{cell: cell{"lock", "w1", 1, defaultVariant}, Mode: modeClosed, Run: 1}, Verify: ptr(1)}
	broken.fail("load broke off")
	broken.fail("bahi verify could not check the ledger")
	for _, r := range []*result{good, broken} {
		if err := r.write(dir); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(filepath.Join(dir, "summary.csv")) // #nosec G304 -- written above
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(header, ",") + `
lock,w1,1,1,closed,default,,,,,,,,,,1,failed,load broke off; bahi verify could not check the ledger,,,,,,
lock,w2,64,1,open,default,100,95.000,950,1.500,9.000,12.250,30.000,0.010417,serialization=3;deadlock=0,0,ok,,10,40,2.500,,0.500,
`
	if string(raw) != want {
		t.Errorf("summary.csv:\n%s\nwant:\n%s", raw, want)
	}
}

func TestReadSummaryWithoutEntries(t *testing.T) {
	var r result
	if _, err := r.readSummary(json.RawMessage(`{}`), time.Second); err == nil || r.Measured {
		t.Errorf("err = %v, measured = %v, want an error", err, r.Measured)
	}
}

func TestCPU(t *testing.T) {
	if v, ok := parseProcStat("42 (a) b) S 1 2 3 4 5 6 7 8 9 10 250 50 0 0"); !ok || v != 3 {
		t.Errorf("process: %v, %v, want 3 s", v, ok)
	}
	for line, want := range map[string]float64{"usage_usec 1500000": 1.5, "2500000000": 2.5} {
		if v, ok := parseCgroupCPU(line); !ok || v != want {
			t.Errorf("%q: %v, %v, want %v s", line, v, ok, want)
		}
	}
	if _, ok := parseCgroupCPU("user_usec 7"); ok {
		t.Error("user_usec is not the total")
	}

	at := func(s int) time.Time { return time.Unix(int64(s), 0) }
	samples := []sample[float64]{{at(0), 0}, {at(10), 1}, {at(20), 21}, {at(30), 99}}
	if v := cores(samples, window{at(11), at(29)}); v == nil || *v != 2 {
		t.Errorf("cores = %v, want 2", v)
	}
	if v := cores(samples[:1], window{at(11), at(29)}); v != nil {
		t.Errorf("cores = %v from one sample, want nil", *v)
	}
}

// The collector understands what the service really sends, and leaves out
// what happened before the window.
func TestCollector(t *testing.T) {
	c, err := startCollector()
	if err != nil {
		t.Fatal(err)
	}
	defer c.stop()
	t.Setenv("OTEL_METRIC_EXPORT_INTERVAL", "20")
	ctx := context.Background()
	tel, shutdown, err := telemetry.Start(ctx, c.url, "test", slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	work := func(n int) {
		for range n {
			tel.Retried(ctx, "serializable", telemetry.Serialization)
			_, end := tel.StartLock(ctx, telemetry.Balances, 2)
			end(nil)
		}
	}
	work(3)
	seen := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return len(c.samples) > 0 && c.samples[len(c.samples)-1].value.counters["bahi_tx_retries_total/serialization"] == 3
	}
	for deadline := time.Now().Add(10 * time.Second); !seen(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no export; is OTEL_METRIC_EXPORT_INTERVAL ignored?")
		}
	}
	start := time.Now()
	work(5)
	if err := shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	m, ok := c.during(window{start, time.Now()})
	if !ok || m.counters["bahi_tx_retries_total/serialization"] != 5 || m.waits["balances"].Count != 5 {
		t.Errorf("during = %+v, %v, want 5 retries and 5 waits", m, ok)
	}
}
