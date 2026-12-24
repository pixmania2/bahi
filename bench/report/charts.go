package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// The charts are SVG files written by hand: GitHub shows them in the report,
// they need no dependency, and a diff shows what changed. They have a light
// background of their own, because a file cannot follow GitHub's theme.
const (
	background = "#ffffff"
	ink        = "#191919"
	inkMuted   = "#666666"
	grid       = "#e4e4e4"
)

// A strategy has the same color and the same shape in both charts. The shape
// tells them apart without color.
var strategyColor = map[string]string{"lock": "#257de0", "serializable": "#f47230"}

const (
	chartWidth  = 860.0
	chartHeight = 400.0
	plotTop     = 112.0
	plotBottom  = 330.0
	margin      = 24.0
)

type canvas struct{ strings.Builder }

func newChart(title, subtitle string) *canvas {
	c := &canvas{}
	fmt.Fprintf(&c.Builder, `<svg xmlns="http://www.w3.org/2000/svg" width="%g" height="%g" viewBox="0 0 %g %g" role="img" font-family="system-ui, 'Segoe UI', Helvetica, Arial, sans-serif">`+"\n",
		chartWidth, chartHeight, chartWidth, chartHeight)
	fmt.Fprintf(&c.Builder, "<title>%s</title>\n", title)
	fmt.Fprintf(&c.Builder, `<rect width="%g" height="%g" fill="%s"/>`+"\n", chartWidth, chartHeight, background)
	c.text(margin, 30, 16, "start", ink, "600", title)
	c.text(margin, 50, 12, "start", inkMuted, "400", subtitle)
	x := margin
	for _, s := range strategies {
		c.marker(x+5, 72, s)
		c.text(x+16, 76, 12, "start", ink, "400", s)
		x += 24 + 7*float64(len(s)) + 16
	}
	return c
}

func (c *canvas) finish() []byte {
	fmt.Fprintln(&c.Builder, "</svg>")
	return []byte(c.String())
}

// px prints a coordinate with one decimal, so that rounding differences
// between machines cannot show.
func px(v float64) string { return strconv.FormatFloat(v, 'f', 1, 64) }

func (c *canvas) text(x, y float64, size int, anchor, color, weight, s string) {
	fmt.Fprintf(&c.Builder, `<text x="%s" y="%s" font-size="%d" text-anchor="%s" fill="%s" font-weight="%s">%s</text>`+"\n",
		px(x), px(y), size, anchor, color, weight, s)
}

func (c *canvas) line(x1, y1, x2, y2, width float64, color string) {
	fmt.Fprintf(&c.Builder, `<line x1="%s" y1="%s" x2="%s" y2="%s" stroke="%s" stroke-width="%g"/>`+"\n",
		px(x1), px(y1), px(x2), px(y2), color, width)
}

// marker draws a circle for lock and a square for serializable, with a ring
// in the background color so that it stays visible on a line.
func (c *canvas) marker(x, y float64, strategy string) {
	if strategy == "lock" {
		fmt.Fprintf(&c.Builder, `<circle cx="%s" cy="%s" r="5" fill="%s" stroke="%s" stroke-width="2"/>`+"\n",
			px(x), px(y), strategyColor[strategy], background)
		return
	}
	fmt.Fprintf(&c.Builder, `<rect x="%s" y="%s" width="9" height="9" fill="%s" stroke="%s" stroke-width="2"/>`+"\n",
		px(x-4.5), px(y-4.5), strategyColor[strategy], background)
}

// point draws the range of the runs as a thin line and the median on it.
func (c *canvas) point(x float64, s spread, scale func(float64) float64, strategy string) {
	c.line(x, scale(s.min), x, scale(s.max), 1.5, strategyColor[strategy])
	c.marker(x, scale(s.median), strategy)
}

// throughputChart shows entries per second against the number of clients, one
// panel per workload. Each panel has its own scale, because the hot account
// limits W2 to a much lower rate than W1 and the question is how the
// strategies compare inside a workload.
func throughputChart(runs []run) []byte {
	c := newChart("Throughput at saturation, by number of clients",
		"Entries per second, closed loop. Marker: median of the clean runs. Line through it: lowest to highest run. Each panel has its own scale.")
	names := map[string]string{"w1": "W1, uniform accounts", "w2": "W2, one hot account"}
	panelWidth := (chartWidth - margin) / float64(len(workloads))
	for i, w := range workloads {
		left := margin + float64(i)*panelWidth + 48
		right := margin + float64(i+1)*panelWidth - 24

		points := map[string]map[int]spread{}
		highest := 0.0
		for _, s := range strategies {
			points[s] = map[int]spread{}
			for _, n := range clients {
				if v, ok := over(inCell(runs, cell{s, w, n, "closed", "default"}), achieved.value); ok {
					points[s][n] = v
					highest = max(highest, v.max)
				}
			}
		}
		c.text(left, plotTop-14, 13, "start", ink, "600", names[w])
		if highest == 0 {
			c.text((left+right)/2, (plotTop+plotBottom)/2, 12, "middle", inkMuted, "400", "no clean runs")
			continue
		}
		step := niceStep(highest / 4)
		top := step * math.Ceil(highest/step)
		scale := func(v float64) float64 { return plotBottom - v/top*(plotBottom-plotTop) }
		for k := 0; float64(k)*step <= top+step/2; k++ {
			v := float64(k) * step
			c.line(left, scale(v), right, scale(v), 1, grid)
			c.text(left-8, scale(v)+4, 11, "end", inkMuted, "400", tickLabel(v))
		}
		// The client counts are categories: equal steps, not a linear axis.
		at := func(k int) float64 { return left + (right-left)*(float64(k)+0.5)/float64(len(clients)) }
		for k, n := range clients {
			c.text(at(k), plotBottom+18, 11, "middle", inkMuted, "400", strconv.Itoa(n))
		}
		c.text((left+right)/2, plotBottom+38, 12, "middle", inkMuted, "400", "clients")
		for j, s := range strategies {
			// The two strategies stand side by side, so that their ranges
			// do not cover each other.
			shift := float64(j)*12 - 6
			for k := 1; k < len(clients); k++ {
				a, okA := points[s][clients[k-1]]
				b, okB := points[s][clients[k]]
				if okA && okB { // no line across a cell without a result
					c.line(at(k-1)+shift, scale(a.median), at(k)+shift, scale(b.median), 2, strategyColor[s])
				}
			}
			for k, n := range clients {
				if v, ok := points[s][n]; ok {
					c.point(at(k)+shift, v, scale, s)
				}
			}
		}
	}
	return c.finish()
}

// latencyChart shows the percentiles of W2, one panel per number of clients.
// The panels share one logarithmic scale, because the slowest requests can
// take a hundred times as long as the median.
func latencyChart(runs []run) []byte {
	c := newChart("Latency percentiles of W2, one hot account",
		"Milliseconds on a logarithmic scale, open loop. Marker: median of the clean runs. Line through it: lowest to highest run.")
	percentiles := []struct {
		name string
		metric
	}{{"p50", p50}, {"p99", p99}, {"p99.9", p999}}

	lowest, highest := math.Inf(1), 0.0
	for _, s := range strategies {
		for _, n := range clients {
			for _, p := range percentiles {
				if v, ok := over(inCell(runs, cell{s, "w2", n, "open", "default"}), p.value); ok {
					// Zero has no place on a logarithmic scale.
					lowest, highest = min(lowest, max(v.min, 0.01)), max(highest, v.max, 0.01)
				}
			}
		}
	}
	left, right := margin+48, chartWidth-24
	if highest == 0 {
		c.text(chartWidth/2, (plotTop+plotBottom)/2, 12, "middle", inkMuted, "400", "no clean runs")
		return c.finish()
	}
	first, last := math.Floor(math.Log10(lowest)), math.Ceil(math.Log10(highest))
	if last == first {
		last++
	}
	scale := func(v float64) float64 {
		return plotBottom - (math.Log10(max(v, 0.01))-first)/(last-first)*(plotBottom-plotTop)
	}
	for e := first; e <= last; e++ {
		y := scale(math.Pow(10, e))
		c.line(left, y, right, y, 1, grid)
		c.text(left-8, y+4, 11, "end", inkMuted, "400", tickLabel(math.Pow(10, e)))
	}

	panelWidth := (right - left) / float64(len(clients))
	for i, n := range clients {
		start := left + float64(i)*panelWidth
		label := fmt.Sprintf("%d clients", n)
		if n == 1 {
			label = "1 client"
		}
		c.text(start+panelWidth/2, plotTop-14, 13, "middle", ink, "600", label)
		if i > 0 {
			c.line(start, plotTop, start, plotBottom, 1, grid)
		}
		var rates []string
		for j, s := range strategies {
			found := inCell(runs, cell{s, "w2", n, "open", "default"})
			for k, p := range percentiles {
				x := start + panelWidth*(float64(k)+0.5)/float64(len(percentiles))
				if j == 0 {
					c.text(x, plotBottom+18, 11, "middle", inkMuted, "400", p.name)
				}
				if v, ok := over(found, p.value); ok {
					c.point(x+float64(j)*16-8, v, scale, s)
				}
			}
			// The strategies run at different rates; the chart must say so.
			rate := s + " –"
			if v, ok := over(found, target.value); ok {
				rate = s + " " + formatRate(v.median) + "/s"
			}
			rates = append(rates, rate)
		}
		c.text(start+panelWidth/2, plotBottom+38, 11, "middle", inkMuted, "400", "load: "+strings.Join(rates, ", "))
	}
	return c.finish()
}

// niceStep rounds up to 1, 2 or 5 times a power of ten.
func niceStep(v float64) float64 {
	power := math.Pow(10, math.Floor(math.Log10(v)))
	for _, m := range []float64{1, 2, 5} {
		if v <= m*power {
			return m * power
		}
	}
	return 10 * power
}

func tickLabel(v float64) string {
	if v >= 1 || v == 0 {
		return formatCount(v)
	}
	return strconv.FormatFloat(v, 'g', 2, 64)
}
