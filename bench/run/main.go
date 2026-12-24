// Command run is the benchmark harness of Bahi (`make bench`, issue W6-03).
//
// It compares the two concurrency strategies on two workloads, and checks the
// ledger after every run (design §14). docs/benchmarks/README.md says how to
// use it and what the results mean.
//
// Every run gets a fresh copy of the same seeded database and its own
// `bahi serve`. The load comes from k6, which runs beside them on the same
// machine.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// config is what one call of the harness was asked to do.
type config struct {
	mode     string // closed or open
	cell     string // "" for the whole matrix
	runs     int
	warmup   time.Duration
	duration time.Duration
	rate     int // open only; 0 = loadFactor of the closed result

	dir       string // docs/benchmarks/<date>-<name>
	bahi, k6  string // paths of the binaries
	container string // the PostgreSQL container, "" if there is none
}

// cleanName is what -name may contain, because it becomes a directory.
var cleanName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	var c config
	fs := flag.NewFlagSet("bench/run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.mode, "mode", modeClosed, "closed (find the highest rate) or open (latency at a fixed rate)")
	fs.StringVar(&c.cell, "cell", "", "run one cell, such as lock-w2-64 or lock-w1-64-nochecks (default: all)")
	fs.IntVar(&c.runs, "runs", 3, "runs per cell")
	fs.DurationVar(&c.warmup, "warmup", 30*time.Second, "load before the measured window, discarded")
	fs.DurationVar(&c.duration, "duration", time.Minute, "measured window")
	fs.IntVar(&c.rate, "rate", 0, "open mode: entries per second (default: 70% of the closed result of the cell)")
	name := fs.String("name", "m1", "name of the result directory")
	date := fs.String("date", time.Now().Format(time.DateOnly), "date of the result directory; give the old one to go on with it")
	fs.StringVar(&c.bahi, "bahi", "./bin/bahi", "path of the bahi binary")
	fs.StringVar(&c.k6, "k6", "k6", "path of the k6 binary")
	fs.StringVar(&c.container, "container", "", "id of the PostgreSQL container, to measure its CPU")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	_, dateErr := time.Parse(time.DateOnly, *date)
	switch {
	case fs.NArg() > 0:
		return usage(stderr, "unexpected argument "+fs.Arg(0))
	case c.mode != modeClosed && c.mode != modeOpen:
		return usage(stderr, "-mode must be closed or open")
	case c.runs < 1 || c.warmup < 0 || c.duration < time.Second || c.rate < 0:
		return usage(stderr, "-runs, -warmup, -duration (at least 1s) and -rate must be positive")
	case c.rate > 0 && c.mode != modeOpen:
		return usage(stderr, "-rate needs -mode open")
	case !cleanName.MatchString(*name) || dateErr != nil:
		return usage(stderr, "-name takes a-z, 0-9 and -, and -date is YYYY-MM-DD")
	}
	cells, err := selectCells(c.mode, c.cell)
	if err != nil {
		return usage(stderr, err.Error())
	}
	c.dir = filepath.Join("docs", "benchmarks", *date+"-"+*name)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	failed, err := bench(ctx, c, cells, getenv, stdout)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "bench: %v\n", err)
		return 1
	}
	if failed > 0 {
		_, _ = fmt.Fprintf(stderr, "bench: %d run(s) failed; summary.csv gives the reasons\n", failed)
		return 1
	}
	return 0
}

func usage(w io.Writer, message string) int {
	_, _ = fmt.Fprintln(w, "bench: "+message)
	return 2
}

// bench does the runs that have no result yet and returns how many of them
// failed. Steps:
//  1. Read the environment, and check that results that are already in the
//     directory were measured with the same settings.
//  2. Create and seed the template database.
//  3. Write environment.json, if it is not there yet.
//  4. For run 1, 2, 3: for each cell: measure it, and write its file and
//     summary.csv.
//
// An error means that the harness could not go on. That is not a result, so
// nothing is recorded for the run it happened in, and calling the harness
// again goes on from there. A run that started and broke is a result.
func bench(ctx context.Context, c config, cells []cell, getenv func(string) string, out io.Writer) (failed int, err error) {
	todo := plan(c, cells)
	_, _ = fmt.Fprintf(out, "%s: %d of %d run(s) to do, about %s\n", c.dir, len(todo), len(cells)*c.runs,
		(time.Duration(len(todo)) * (c.warmup + c.duration + 15*time.Second)).Round(10*time.Second))
	if len(todo) == 0 {
		return 0, nil
	}

	tmp, err := os.MkdirTemp("", "bahi-bench-")
	if err != nil {
		return 0, err
	}
	defer func() {
		// The service logs are worth keeping only if something went wrong.
		if failed > 0 || err != nil {
			_, _ = fmt.Fprintln(out, "service logs kept in "+tmp)
			return
		}
		_ = os.RemoveAll(tmp)
	}()

	db, err := openDatabases(ctx, getenv)
	if err != nil {
		return 0, err
	}
	// Not ctx: the databases are removed after Ctrl-C too.
	defer func() { db.close(context.WithoutCancel(ctx)) }()
	env, err := readEnvironment(ctx, c, db.super)
	if err != nil {
		return 0, err
	}
	if err := env.check(c.dir); err != nil {
		return 0, err
	}

	_, _ = fmt.Fprintf(out, "seeding %d accounts\n", seedAccounts)
	h := &harness{config: c, tmp: tmp, db: db, getenv: getenv}
	if err := h.seed(ctx); err != nil {
		return 0, fmt.Errorf("seed: %w", err)
	}
	if err := env.record(c.dir); err != nil {
		return 0, err
	}

	for i, r := range todo {
		if r.Mode == modeOpen {
			if r.TargetRate, err = c.openRate(r.cell); err != nil {
				return failed, err
			}
		}
		_, _ = fmt.Fprintf(out, "[%d/%d] %-34s ", i+1, len(todo), r.id())
		res, err := h.measure(ctx, r)
		if ctx.Err() != nil {
			_, _ = fmt.Fprintln(out, "interrupted, not recorded")
			return failed, errors.New("interrupted; the same command goes on from here")
		}
		if err != nil {
			_, _ = fmt.Fprintln(out, "not started")
			return failed, fmt.Errorf("%s: %w", r.id(), err)
		}
		if err := res.write(c.dir); err != nil {
			return failed, err
		}
		if res.Status != statusOK {
			failed++
		}
		_, _ = fmt.Fprintln(out, res)
	}
	return failed, nil
}
