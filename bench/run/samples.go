package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

// window is the measured part of a run.
type window struct{ start, end time.Time }

// sample is the value of something that only grows, at one moment.
type sample[T any] struct {
	at    time.Time
	value T
}

// edges returns the last samples at or before the start and the end of the
// window. The samples are a second apart, so each edge is at most about a
// second early. ok is false if there are no two different ones.
func edges[T any](samples []sample[T], w window) (from, to sample[T], ok bool) {
	for _, s := range samples {
		if !s.at.After(w.start) {
			from = s
		}
		if !s.at.After(w.end) {
			to = s
		}
	}
	return from, to, !from.at.IsZero() && to.at.After(from.at)
}

// cores returns the average number of CPU cores in use during the window,
// nil if it was not measured. The values are CPU seconds.
func cores(samples []sample[float64], w window) *float64 {
	from, to, ok := edges(samples, w)
	if !ok {
		return nil
	}
	v := (to.value - from.value) / to.at.Sub(from.at).Seconds()
	return &v
}

// cpuClock collects CPU seconds in the background.
type cpuClock struct {
	mu      sync.Mutex
	samples []sample[float64]
}

func (c *cpuClock) add(seconds float64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.samples = append(c.samples, sample[float64]{time.Now(), seconds})
}

func (c *cpuClock) during(w window) *float64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return cores(c.samples, w)
}

// watchProcess reads the CPU time of a process every second until ctx ends or
// the process does. On a system without /proc it collects nothing.
func watchProcess(ctx context.Context, pid int) *cpuClock {
	c := &cpuClock{}
	go func() {
		for {
			raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			if err != nil {
				return
			}
			if seconds, ok := parseProcStat(string(raw)); ok {
				c.add(seconds)
			}
			select {
			case <-time.After(time.Second):
			case <-ctx.Done():
				return
			}
		}
	}()
	return c
}

// parseProcStat returns user plus system time, fields 14 and 15 of
// /proc/<pid>/stat, in units of 1/100 s. Field 2 is the program name in
// parentheses and may contain spaces, so the count starts behind it.
func parseProcStat(stat string) (float64, bool) {
	_, rest, found := cutLast(stat, ")")
	fields := strings.Fields(rest) // fields[0] is field 3
	if !found || len(fields) < 13 {
		return 0, false
	}
	user, err1 := strconv.ParseFloat(fields[11], 64)
	system, err2 := strconv.ParseFloat(fields[12], 64)
	return (user + system) / 100, err1 == nil && err2 == nil
}

func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return s, "", false
}

// watchContainer reads the CPU time of a container every second, from inside
// it, for at most limit. `docker stats` would give a percentage over an
// interval of its own choice and needs about two seconds for each value.
func watchContainer(ctx context.Context, id string, limit time.Duration) *cpuClock {
	c := &cpuClock{}
	if id == "" {
		return c
	}
	// The first file is that of cgroup v2, the second that of v1. The loop is
	// counted, because it goes on in the container if this process dies.
	script := fmt.Sprintf(`i=0; while [ $i -lt %d ]; do
		cat /sys/fs/cgroup/cpu.stat 2>/dev/null || cat /sys/fs/cgroup/cpuacct/cpuacct.usage || exit
		i=$((i+1)); sleep 1; done`, int(limit.Seconds()))
	cmd := exec.CommandContext(ctx, "docker", "exec", id, "sh", "-c", script) // #nosec G204 -- the id is the caller's own flag
	stdout, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return c
	}
	go func() {
		for lines := bufio.NewScanner(stdout); lines.Scan(); {
			if seconds, ok := parseCgroupCPU(lines.Text()); ok {
				c.add(seconds)
			}
		}
		_ = cmd.Wait()
	}()
	return c
}

// parseCgroupCPU reads a line of cpu.stat (cgroup v2: a line for each value,
// in microseconds) or of cpuacct.usage (v1: only the total, in nanoseconds).
func parseCgroupCPU(line string) (seconds float64, ok bool) {
	usec, v2 := strings.CutPrefix(line, "usage_usec ")
	v, err := strconv.ParseFloat(usec, 64)
	if v2 {
		return v / 1e6, err == nil
	}
	return v / 1e9, err == nil // the other lines of cpu.stat are not numbers
}

// serviceMetrics is one export of the service's metrics: the counters by
// "name/label value", and the lock waits by lock. All of them count from the
// start of the service.
type serviceMetrics struct {
	counters map[string]int64
	waits    map[string]histogram
}

// histogram counts waits in buckets. Bucket i holds the waits up to
// Bounds[i] seconds; the last one holds the rest.
type histogram struct {
	Count  uint64    `json:"count"`
	Sum    float64   `json:"sum_seconds"`
	Bounds []float64 `json:"bounds_seconds"`
	Counts []uint64  `json:"counts"`
}

func (h histogram) minus(earlier histogram) histogram {
	h.Count -= earlier.Count
	h.Sum -= earlier.Sum
	counts := append([]uint64(nil), h.Counts...)
	for i := range earlier.Counts { // none if the earlier export had no such lock yet
		counts[i] -= earlier.Counts[i]
	}
	h.Counts = counts
	return h
}

// collector receives the metrics of `bahi serve`. It is a small stand-in for
// an OpenTelemetry collector and Prometheus, which would need CPU of the
// machine that is being measured and round a short run to their own interval.
type collector struct {
	url string
	srv *http.Server

	mu      sync.Mutex
	samples []sample[serviceMetrics]
}

func startCollector() (*collector, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	c := &collector{url: "http://" + ln.Addr().String()}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/metrics", c.receive)
	c.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = c.srv.Serve(ln) }() // ends with stop
	return c, nil
}

func (c *collector) stop() { _ = c.srv.Close() }

func (c *collector) receive(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	// MetricsData has the same encoding as the request message of the
	// protocol, whose package would bring gRPC with it.
	var data metricspb.MetricsData
	if err != nil || proto.Unmarshal(body, &data) != nil {
		http.Error(w, "not an OTLP metrics request", http.StatusBadRequest)
		return
	}
	s := sample[serviceMetrics]{value: serviceMetrics{counters: map[string]int64{}, waits: map[string]histogram{}}}
	// The time inside the export says when the service read its counters.
	seen := func(unixNano uint64) { s.at = time.Unix(0, int64(unixNano)) } // #nosec G115 -- a time of this century
	for _, resource := range data.GetResourceMetrics() {
		for _, scope := range resource.GetScopeMetrics() {
			for _, m := range scope.GetMetrics() {
				for _, p := range m.GetSum().GetDataPoints() {
					seen(p.GetTimeUnixNano())
					name := m.GetName()
					for _, label := range p.GetAttributes() {
						if label.GetKey() == "reason" {
							name += "/" + label.GetValue().GetStringValue()
						}
					}
					s.value.counters[name] += p.GetAsInt()
				}
				if m.GetName() != "bahi_lock_wait_seconds" {
					continue
				}
				for _, p := range m.GetHistogram().GetDataPoints() {
					for _, label := range p.GetAttributes() {
						if label.GetKey() == "lock" {
							s.value.waits[label.GetValue().GetStringValue()] = histogram{
								Count: p.GetCount(), Sum: p.GetSum(), Bounds: p.GetExplicitBounds(), Counts: p.GetBucketCounts(),
							}
						}
					}
				}
			}
		}
	}
	if !s.at.IsZero() {
		c.mu.Lock()
		c.samples = append(c.samples, s)
		c.mu.Unlock()
	}
}

// during returns what the service counted in the window.
func (c *collector) during(w window) (serviceMetrics, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	from, to, ok := edges(c.samples, w)
	if !ok {
		return serviceMetrics{}, false
	}
	diff := serviceMetrics{counters: map[string]int64{}, waits: map[string]histogram{}}
	for name, v := range to.value.counters {
		diff.counters[name] = v - from.value.counters[name]
	}
	for lock, h := range to.value.waits {
		diff.waits[lock] = h.minus(from.value.waits[lock])
	}
	return diff, true
}
