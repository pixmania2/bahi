// Package telemetrytest keeps metrics and spans in memory, for tests.
package telemetrytest

import (
	"context"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/pixmania2/bahi/internal/telemetry"
)

// Recorder is a Telemetry and what was recorded with it.
type Recorder struct {
	*telemetry.Telemetry
	t      *testing.T
	reader *sdkmetric.ManualReader
	spans  *tracetest.SpanRecorder
}

// New returns an empty Recorder.
func New(t *testing.T) *Recorder {
	t.Helper()
	r := &Recorder{t: t, reader: sdkmetric.NewManualReader(), spans: tracetest.NewSpanRecorder()}
	tel, err := telemetry.New(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(r.spans)),
		sdkmetric.NewMeterProvider(sdkmetric.WithReader(r.reader)))
	if err != nil {
		t.Fatal(err)
	}
	r.Telemetry = tel
	return r
}

// Point is one time series: a metric with one set of labels.
type Point struct {
	Metric string
	Labels attribute.Set
	// Count is a counter's or gauge's value, or how many times a histogram
	// was recorded.
	Count int64
	Sum   float64 // of a histogram
}

// Points returns every time series as it is now.
func (r *Recorder) Points() []Point {
	r.t.Helper()
	var rm metricdata.ResourceMetrics
	if err := r.reader.Collect(context.Background(), &rm); err != nil {
		r.t.Fatal(err)
	}
	var out []Point
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range data.DataPoints {
					out = append(out, Point{Metric: m.Name, Labels: p.Attributes, Count: p.Value})
				}
			case metricdata.Gauge[int64]:
				for _, p := range data.DataPoints {
					out = append(out, Point{Metric: m.Name, Labels: p.Attributes, Count: p.Value})
				}
			case metricdata.Histogram[float64]:
				for _, p := range data.DataPoints {
					out = append(out, Point{Metric: m.Name, Labels: p.Attributes, Count: int64(p.Count), Sum: p.Sum}) // #nosec G115 -- a small count
				}
			default:
				r.t.Fatalf("%s has the unexpected type %T", m.Name, m.Data)
			}
		}
	}
	return out
}

// Count returns the count of the time series with exactly these labels, or 0
// if there is none.
func (r *Recorder) Count(metric string, labels ...attribute.KeyValue) int64 {
	r.t.Helper()
	want := attribute.NewSet(labels...)
	for _, p := range r.Points() {
		if p.Metric == metric && p.Labels.Equals(&want) {
			return p.Count
		}
	}
	return 0
}

// Spans returns the ended spans with this name, oldest first. An empty name
// means all.
func (r *Recorder) Spans(name string) []sdktrace.ReadOnlySpan {
	var out []sdktrace.ReadOnlySpan
	for _, s := range r.spans.Ended() {
		if name == "" || s.Name() == name {
			out = append(out, s)
		}
	}
	return out
}

// Attributes returns a span's attributes by name.
func Attributes(s sdktrace.ReadOnlySpan) map[string]any {
	out := map[string]any{}
	for _, a := range s.Attributes() {
		out[string(a.Key)] = a.Value.AsInterface()
	}
	return out
}
