package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/api"
	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/api/reqinfo"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/telemetry"
)

// Environment variables read by `bahi serve` (BAHI_KEY_PEPPER is shared
// with `bahi admin`).
const (
	envHTTPAddr       = "BAHI_HTTP_ADDR"            // listen address; default defaultHTTPAddr
	envAppDatabaseURL = "BAHI_APP_DATABASE_URL"     // connection as bahi_app (RLS applies)
	envStrategy       = "BAHI_CONCURRENCY_STRATEGY" // lock (default) or serializable
	// The standard OpenTelemetry name: the collector's OTLP/HTTP base URL.
	envOTLPEndpoint = "OTEL_EXPORTER_OTLP_ENDPOINT" // default: no telemetry
)

// defaultHTTPAddr matches the contract's local server URL
// (http://localhost:8081/v1). 8080 is taken by the Redpanda Console in the
// platform docker-compose.
const defaultHTTPAddr = ":8081"

// Server timeouts. ReadHeaderTimeout stops a client from holding a
// connection open by sending headers slowly (Slowloris); ReadTimeout and
// WriteTimeout bound a whole request; ShutdownTimeout is how long in-flight
// requests get to finish after SIGINT or SIGTERM.
const (
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 120 * time.Second
	shutdownTimeout   = 15 * time.Second
	telemetryTimeout  = 3 * time.Second // to send the last metrics and spans
)

// runServe runs `bahi serve` until SIGINT or SIGTERM.
func runServe(args []string, getenv func(string) string, _, stderr io.Writer) int {
	fs := flag.NewFlagSet("bahi serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: bahi serve")
		_, _ = fmt.Fprintf(stderr, "Environment: %s (required), %s (required), %s (default %s), %s (lock or serializable, default lock), %s (default: no telemetry).\n",
			envAppDatabaseURL, envKeyPepper, envHTTPAddr, defaultHTTPAddr, envStrategy, envOTLPEndpoint)
	}
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return exitUsage
	}

	// NotifyContext cancels ctx on the first SIGINT or SIGTERM. stop
	// restores the default behaviour, so a second Ctrl-C kills the process
	// even if shutdown hangs.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return serve(ctx, getenv, stderr, nil)
}

// serve does the work of runServe. It returns when ctx is cancelled and
// the server has shut down. onListen, if not nil, is called with the bound
// address once the server accepts connections (tests listen on port 0).
//
// Steps:
//  1. Read and check the configuration; exit 1 on a missing value.
//  2. Start the telemetry, which does nothing without an endpoint.
//  3. Create the database pool (lazy: no connection yet, so the server
//     starts even if the database is down; /readyz reports that).
//  4. Build the store, the API-key authenticator and the HTTP handler.
//  5. Listen, then serve in a goroutine.
//  6. Wait for ctx to be cancelled or the server to fail.
//  7. Shut down: stop accepting, wait up to shutdownTimeout for in-flight
//     requests, then send the last telemetry and
//     close the pool.
func serve(ctx context.Context, getenv func(string) string, stderr io.Writer, onListen func(addr string)) int {
	log := slog.New(reqinfo.LogHandler(slog.NewJSONHandler(stderr, nil)))

	addr := getenv(envHTTPAddr)
	if addr == "" {
		addr = defaultHTTPAddr
	}
	dbURL := getenv(envAppDatabaseURL)
	if dbURL == "" {
		log.Error("configuration", slog.String("error", envAppDatabaseURL+" is not set"))
		return exitError
	}
	pepper := []byte(getenv(envKeyPepper))

	tel, stopTelemetry, err := telemetry.Start(ctx, getenv(envOTLPEndpoint), version, log)
	if err != nil {
		log.Error("configuration", slog.String("error", envOTLPEndpoint+": "+err.Error()))
		return exitError
	}

	poolCfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		// The message does not include the password.
		log.Error("database pool", slog.String("error", err.Error()))
		return exitError
	}
	pool, err := store.NewPool(ctx, poolCfg, tel)
	if err != nil {
		log.Error("database pool", slog.String("error", err.Error()))
		return exitError
	}
	defer pool.Close()
	// Deferred functions run last to first, so this one runs before the pool
	// closes. ctx is already cancelled by then.
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), telemetryTimeout)
		defer cancel()
		if err := stopTelemetry(ctx); err != nil {
			log.Warn("telemetry shutdown", slog.String("error", err.Error()))
		}
	}()

	st, err := store.New(pool, store.Config{Strategy: store.Strategy(getenv(envStrategy)), Telemetry: tel})
	if err != nil {
		log.Error("store", slog.String("error", err.Error()))
		return exitError
	}
	authn, err := auth.NewKeyAuthenticator(st, pepper)
	if err != nil {
		log.Error("configuration", slog.String("error", err.Error()))
		return exitError
	}

	srv := &http.Server{
		Handler: api.NewHandler(api.Config{
			Logger: log, Telemetry: tel,
			Auth:   authn,
			Ready:  pool.Ping,
			Routes: api.Routes(st, log),
		}),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Error("listen", slog.String("error", err.Error()))
		return exitError
	}
	log.Info("listening", slog.String("addr", ln.Addr().String()), slog.String("version", version))
	if onListen != nil {
		onListen(ln.Addr().String())
	}

	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()

	select {
	case err := <-serveErr:
		// Serve only returns early on a listener failure.
		log.Error("serve", slog.String("error", err.Error()))
		return exitError
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Error("shutdown", slog.String("error", err.Error()))
		return exitError
	}
	if err := <-serveErr; err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("serve", slog.String("error", err.Error()))
		return exitError
	}
	log.Info("stopped")
	return exitOK
}
