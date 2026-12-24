package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// exportInterval is how often the metrics are sent. The library's default of
// 60 seconds makes a dashboard follow a short load test too slowly. The
// standard variable OTEL_METRIC_EXPORT_INTERVAL (milliseconds) replaces it.
const (
	exportInterval    = 10 * time.Second
	envExportInterval = "OTEL_METRIC_EXPORT_INTERVAL"
)

// Start returns a Telemetry that sends metrics and spans to the collector at
// endpoint, such as http://localhost:4318, with OTLP over HTTP. With an empty
// endpoint it returns Off().
//
// Sending happens in the background. A collector that is down does not stop
// the service or slow a request: the data is dropped and a warning logged.
//
// The caller must call shutdown at the end. It sends what is left.
func Start(ctx context.Context, endpoint, version string, log *slog.Logger) (_ *Telemetry, shutdown func(context.Context) error, err error) {
	if endpoint == "" {
		return Off(), func(context.Context) error { return nil }, nil
	}
	base, err := url.Parse(endpoint)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") {
		// The value is left out: it could contain a password.
		return nil, nil, errors.New("telemetry: the endpoint must be a URL such as http://localhost:4318")
	}
	spans, err := otlptracehttp.New(ctx, otlptracehttp.WithEndpointURL(base.JoinPath("v1", "traces").String()))
	if err != nil {
		return nil, nil, fmt.Errorf("telemetry: trace exporter: %w", err)
	}
	metrics, err := otlpmetrichttp.New(ctx, otlpmetrichttp.WithEndpointURL(base.JoinPath("v1", "metrics").String()))
	if err != nil {
		return nil, nil, fmt.Errorf("telemetry: metric exporter: %w", err)
	}
	// The instance id keeps the counters of two processes apart. WithFromEnv
	// comes last, so OTEL_SERVICE_NAME can override the name.
	res, err := resource.New(ctx, resource.WithTelemetrySDK(),
		resource.WithAttributes(attribute.String("service.name", "bahi"),
			attribute.String("service.version", version),
			attribute.String("service.instance.id", uuid.NewString())),
		resource.WithFromEnv())
	if err != nil {
		return nil, nil, fmt.Errorf("telemetry: resource: %w", err)
	}

	// The library reports a failed export to this handler, which is one for
	// the whole process.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
		log.Warn("telemetry", slog.String("error", err.Error()))
	}))
	tp := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(spans))
	// The library reads the variable itself, but an option would win over it.
	var interval []sdkmetric.PeriodicReaderOption
	if os.Getenv(envExportInterval) == "" {
		interval = append(interval, sdkmetric.WithInterval(exportInterval))
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res),
		sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics, interval...)))
	shutdown = func(ctx context.Context) error {
		return errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx))
	}
	t, err := New(tp, mp)
	if err != nil {
		return nil, nil, errors.Join(err, shutdown(ctx))
	}
	return t, shutdown, nil
}
