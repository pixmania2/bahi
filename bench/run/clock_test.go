package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The bad readings are what WSL did on 2026-12-25: a clock 3% fast, and a
// time of day that was set back by 0.9 s every 30 s.
func TestClockProblems(t *testing.T) {
	const s = int64(time.Second)
	for name, c := range map[string]struct {
		mono, wall func(raw int64) int64
		want       string
	}{
		"exact":             {func(r int64) int64 { return r }, func(r int64) int64 { return r + 5*s }, ""},
		"normal correction": {func(r int64) int64 { return r + r/2000 }, func(r int64) int64 { return r + r/2000 }, ""},
		"fast":              {func(r int64) int64 { return r + r*3/100 }, func(r int64) int64 { return r }, "+3.0% wrong"},
		"jumps back":        {func(r int64) int64 { return r }, func(r int64) int64 { return r + r%(30*s)*3/100 }, "+0.87 s"},
	} {
		var readings []clocks
		for raw := int64(0); raw <= 90*s; raw += s {
			readings = append(readings, clocks{raw, c.mono(raw), c.wall(raw)})
		}
		got := compareClocks(readings).problem()
		if (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestReadClocks(t *testing.T) {
	w, err := watchClocks(t.Context())
	if err != nil {
		t.Skip(err)
	}
	time.Sleep(20 * time.Millisecond)
	if c := w.check(); c.Over < 0.02 || c.Over > 10 {
		t.Errorf("compared over %v s, want at least 0.02", c.Over)
	}
}

// Requests missing from the window are dropped ones only if k6 dropped any.
func TestDropped(t *testing.T) {
	for _, c := range []struct {
		k6   string
		want int64
	}{{``, 0}, {`, "dropped_iterations": {"values": {"count": 15}}`, 15}, {`, "dropped_iterations": {"values": {"count": 90}}`, 40}} {
		r := &result{oneRun: oneRun{Mode: modeOpen, TargetRate: 100}}
		if _, err := r.readSummary(json.RawMessage(`{"entries": {"values": {"count": 960}}`+c.k6+`}`), 10*time.Second); err != nil {
			t.Fatal(err)
		}
		if r.Dropped != c.want {
			t.Errorf("k6 %q: %d dropped, want %d", c.k6, r.Dropped, c.want)
		}
	}
}
