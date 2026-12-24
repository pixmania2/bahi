package main

import (
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
)

// The names that appear in cells, file names and summary.csv.
const (
	modeClosed = "closed"
	modeOpen   = "open"

	// noChecks is the variant without the balance trigger and the limit
	// CHECKs. It prices them (design §14) and is never a way to run Bahi.
	defaultVariant = "default"
	noChecks       = "nochecks"
)

// loadFactor is the part of a cell's highest rate at which the open loop
// measures latency (issue W6-04).
const loadFactor = 0.7

// cell is one combination of the matrix.
type cell struct {
	Strategy string `json:"strategy"` // lock or serializable
	Workload string `json:"workload"` // w1 or w2
	Clients  int    `json:"clients"`
	Variant  string `json:"variant"` // default or nochecks
}

func (c cell) String() string {
	s := fmt.Sprintf("%s-%s-%d", c.Strategy, c.Workload, c.Clients)
	if c.Variant != defaultVariant {
		s += "-" + c.Variant
	}
	return s
}

// matrix returns the cells of a mode: 14 closed ones or 12 open ones. The
// strategies are next to each other, so that they are measured under the
// most similar conditions.
func matrix(mode string) []cell {
	var cells []cell
	add := func(workload string, clients int, variant string) {
		for _, strategy := range []string{"lock", "serializable"} {
			cells = append(cells, cell{strategy, workload, clients, variant})
		}
	}
	for _, workload := range []string{"w1", "w2"} {
		for _, clients := range []int{1, 16, 64} {
			add(workload, clients, defaultVariant)
			if mode == modeClosed && workload == "w1" && clients == 64 {
				add(workload, clients, noChecks)
			}
		}
	}
	return cells
}

func selectCells(mode, name string) ([]cell, error) {
	cells := matrix(mode)
	if name == "" {
		return cells, nil
	}
	var names []string
	for _, c := range cells {
		if c.String() == name {
			return []cell{c}, nil
		}
		names = append(names, c.String())
	}
	return nil, fmt.Errorf("no %s cell %q; there are: %s", mode, name, strings.Join(names, ", "))
}

// oneRun is one run of a cell, before it has a result.
type oneRun struct {
	cell
	Mode       string `json:"mode"`
	Run        int    `json:"run"`
	TargetRate int    `json:"target_rate,omitempty"` // open only
}

func (r oneRun) id() string { return fmt.Sprintf("%s-%s-%d", r.cell, r.Mode, r.Run) }

// plan lists the runs that have no result file yet. A result is never
// replaced, a failed one included, so a bad number cannot be rolled again
// unnoticed.
//
// The order is run 1 of every cell, then run 2, then run 3. If the laptop
// gets slower while it warms up, that shows as a wider spread in every cell
// and does not look like a difference between two of them.
func plan(c config, cells []cell) []oneRun {
	var todo []oneRun
	for n := 1; n <= c.runs; n++ {
		for _, cell := range cells {
			r := oneRun{cell: cell, Mode: c.mode, Run: n}
			if _, err := os.Stat(resultPath(c.dir, r)); errors.Is(err, os.ErrNotExist) {
				todo = append(todo, r)
			}
		}
	}
	return todo
}

// openRate returns the arrival rate for an open run: -rate, or else
// loadFactor of the median rate that the cell's clean closed runs reached.
func (c config) openRate(cell cell) (int, error) {
	if c.rate > 0 {
		return c.rate, nil
	}
	results, err := readResults(c.dir)
	if err != nil {
		return 0, err
	}
	var rates []float64
	for _, r := range results {
		if r.cell == cell && r.Mode == modeClosed && r.Status == statusOK {
			rates = append(rates, r.AchievedRate)
		}
	}
	if len(rates) == 0 {
		return 0, fmt.Errorf("%s has no clean closed run in %s to take the rate from; run -mode closed first or give -rate", cell, c.dir)
	}
	return max(1, int(math.Round(loadFactor*median(rates)))), nil
}

func median(v []float64) float64 {
	v = slices.Sorted(slices.Values(v))
	mid := len(v) / 2
	if len(v)%2 == 1 {
		return v[mid]
	}
	return (v[mid-1] + v[mid]) / 2
}
