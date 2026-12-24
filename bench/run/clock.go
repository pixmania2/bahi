package main

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"
)

// maxClockError is how wrong a clock may be. Time synchronisation on a
// healthy machine changes the speed by up to 0.05%.
const maxClockError = 0.003

// The clocks of one moment, as nanoseconds since some start of their own.
type clocks struct {
	raw  int64 // the hardware's own speed, which nothing adjusts
	mono int64 // measures every latency and duration, in k6 and in Go
	wall int64 // the time of day, which cuts out the measured window
}

// clockCheck is how the two clocks in use moved against the raw one. WSL can
// make them run several percent wrong, and then every rate and latency is
// wrong by as much.
type clockCheck struct {
	Speed float64 `json:"speed_error"`  // of mono: 0.03 is 3% too fast
	Wall  float64 `json:"wall_error_s"` // largest error of the time of day since the start, in seconds
	Over  float64 `json:"seconds"`      // how long they were compared
}

// compareClocks compares each reading with the first one.
func compareClocks(readings []clocks) clockCheck {
	var c clockCheck
	first, last := readings[0], readings[len(readings)-1]
	if last.raw == first.raw {
		return c
	}
	c.Over = seconds(last.raw - first.raw)
	c.Speed = float64(last.mono-first.mono)/float64(last.raw-first.raw) - 1
	for _, r := range readings {
		if off := seconds((r.wall - first.wall) - (r.raw - first.raw)); math.Abs(off) > math.Abs(c.Wall) {
			c.Wall = off
		}
	}
	return c
}

func seconds(ns int64) float64 { return float64(ns) / 1e9 }

// problem says what is wrong, "" if both clocks are good enough.
func (c clockCheck) problem() string {
	if math.Abs(c.Speed) > maxClockError {
		return fmt.Sprintf("the system clock ran %+.1f%% wrong", 100*c.Speed)
	}
	// A time server may correct the time of day by a few milliseconds. In a
	// short trial that is a large share, so 0.1 s is always allowed.
	if math.Abs(c.Wall) > max(0.1, maxClockError*c.Over) {
		return fmt.Sprintf("the time of day was off by %+.2f s during the run", c.Wall)
	}
	return ""
}

// clockWatch reads the clocks every second. A single comparison at the end
// would miss a time of day that jumps back and catches up again.
type clockWatch struct {
	mu       sync.Mutex
	readings []clocks
}

func watchClocks(ctx context.Context) (*clockWatch, error) {
	first, err := readClocks()
	if err != nil {
		return nil, fmt.Errorf("read the clocks: %w", err)
	}
	w := &clockWatch{readings: []clocks{first}}
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				w.read()
			}
		}
	}()
	return w, nil
}

func (w *clockWatch) read() {
	if now, err := readClocks(); err == nil { // it worked the first time
		w.mu.Lock()
		w.readings = append(w.readings, now)
		w.mu.Unlock()
	}
}

// check compares the readings up to now.
func (w *clockWatch) check() clockCheck {
	w.read()
	w.mu.Lock()
	defer w.mu.Unlock()
	return compareClocks(w.readings)
}

// checkClocks looks at the clocks for one second before a run, so that a
// wrong clock stops the harness and does not fail one run after the other.
func checkClocks(ctx context.Context) error {
	w, err := watchClocks(ctx)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(time.Second):
	}
	if p := w.check().problem(); p != "" {
		return fmt.Errorf("%s; see \"If the clock is wrong\" in docs/benchmarks/README.md", p)
	}
	return nil
}
