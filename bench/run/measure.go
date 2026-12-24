package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// openUsers is the number of k6 users in open mode. Each carries one request
// at a time. If all are waiting, k6 drops the request that is due, and the
// result says how many (Dropped).
const openUsers = 256

// harness holds what the runs of one call share.
type harness struct {
	config
	tmp    string
	db     *databases
	getenv func(string) string
	key    string // API key of the seeded tenant, never printed
}

// measure does one run. Steps:
//  1. Replace the database with a fresh copy of the template.
//  2. Start `bahi serve` with the strategy, reporting to our collector.
//  3. Run k6: warm-up, then the measured window, without a gap.
//  4. Stop the service, which sends its last metrics.
//  5. Run `bahi verify`.
//
// An error before step 3 means that nothing was measured. From then on
// whatever goes wrong is part of the result.
func (h *harness) measure(ctx context.Context, r oneRun) (*result, error) {
	if err := checkClocks(ctx); err != nil {
		return nil, err
	}
	if err := h.db.reset(ctx, r.Variant); err != nil {
		return nil, fmt.Errorf("reset the database: %w", err)
	}
	metrics, err := startCollector()
	if err != nil {
		return nil, err
	}
	defer metrics.stop()
	srv, err := startService(ctx, h.bahi, filepath.Join(h.tmp, r.id()+".log"),
		"BAHI_CONCURRENCY_STRATEGY="+r.Strategy,
		"BAHI_APP_DATABASE_URL="+h.db.url("bahi_app", runDB, fmt.Sprintf("pool_max_conns=%d", poolSize)),
		"OTEL_EXPORTER_OTLP_ENDPOINT="+metrics.url,
		"OTEL_METRIC_EXPORT_INTERVAL=1000", // ms
		"OTEL_TRACES_SAMPLER=always_off")
	if err != nil {
		return nil, err
	}

	res := &result{oneRun: r, StartedAt: time.Now().UTC().Truncate(time.Second)}
	watch, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	limit := h.warmup + h.duration + time.Minute
	service := watchProcess(watch, srv.cmd.Process.Pid)
	postgres := watchContainer(watch, h.container, limit)

	clock, err := watchClocks(watch)
	if err != nil {
		return nil, errors.Join(err, srv.stop())
	}
	summary, load, loadErr := h.runK6(ctx, r, srv.url, limit)
	drift := clock.check()
	res.Clock = &drift
	stopErr := srv.stop()
	stopWatch()
	res.K6 = summary
	if loadErr != nil {
		res.fail(loadErr.Error())
	} else if w, err := res.readSummary(summary, h.duration); err != nil {
		res.fail(err.Error())
	} else {
		res.readMetrics(metrics, w)
		res.CPU = cpu{Postgres: postgres.during(w), Bahi: service.during(w), K6: load.during(w)}
	}
	if p := drift.problem(); p != "" {
		res.fail(p)
	}
	if stopErr != nil {
		res.fail(stopErr.Error())
	}
	h.verify(ctx, res)
	return res, nil
}

// runK6 returns k6's own metrics, which exist for a run that broke off too.
func (h *harness) runK6(ctx context.Context, r oneRun, url string, limit time.Duration) (json.RawMessage, *cpuClock, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	script := map[string]string{"w1": "w1_uniform.js", "w2": "w2_hot.js"}[r.Workload]
	summaryPath := filepath.Join(h.tmp, r.id()+".json")
	users := r.Clients
	if r.Mode == modeOpen {
		users = openUsers
	}

	// k6 reports usage to its maker unless it is told not to. --address ""
	// turns off its control port.
	cmd := exec.CommandContext(ctx, h.k6, "run", "--quiet", "--no-usage-report", "--address", "", filepath.Join("bench", "k6", script)) // #nosec G204 -- the path is the caller's own flag
	cmd.Env = append(os.Environ(),
		"BENCH_URL="+url, "BENCH_KEY="+h.key, "BENCH_DATE="+bookDate,
		"BENCH_ACCOUNTS="+h.accountsPath(), "BENCH_SUMMARY="+summaryPath,
		"BENCH_MODE="+r.Mode, "BENCH_VUS="+fmt.Sprint(users), "BENCH_RATE="+fmt.Sprint(r.TargetRate),
		"BENCH_WARMUP_MS="+fmt.Sprint(h.warmup.Milliseconds()), "BENCH_DURATION_MS="+fmt.Sprint(h.duration.Milliseconds()))
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("k6: %w", err)
	}
	load := watchProcess(ctx, cmd.Process.Pid)
	err := cmd.Wait()
	summary, readErr := os.ReadFile(summaryPath) // #nosec G304 -- in our own temporary directory
	if readErr != nil {
		summary = nil
	}
	if err != nil {
		return summary, load, fmt.Errorf("load broke off (k6: %w): %s", err, firstError(output.String()))
	}
	return summary, load, nil
}

// firstError returns the message of the first error line of k6's log.
func firstError(log string) string {
	for line := range strings.Lines(log) {
		if strings.Contains(line, "level=error") {
			if _, msg, found := strings.Cut(line, `msg="`); found {
				msg, _, _ = strings.Cut(msg, `" source`)
				return strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(msg), `"`))
			}
		}
	}
	return "no message"
}

// verify runs `bahi verify` on the run's database. A result without a clean
// verify is a failed one, whatever its numbers.
func (h *harness) verify(ctx context.Context, res *result) {
	report, err := runBahi(ctx, h.bahi, []string{"BAHI_VERIFY_DATABASE_URL=" + h.db.url("bahi_verify", runDB)}, "verify", "--json")
	var exit *exec.ExitError
	code := 0
	switch {
	case errors.As(err, &exit):
		code = exit.ExitCode()
	case err != nil:
		code = 1 // it did not run
	}
	res.Verify = &code
	if json.Valid([]byte(report)) && report != "" {
		res.VerifyReport = json.RawMessage(report)
	}
	switch code {
	case 0:
	case 2:
		res.fail("bahi verify found violations")
	default:
		res.fail("bahi verify could not check the ledger")
	}
}
