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
)

// Environment variables read by `bahi serve` (BAHI_KEY_PEPPER is shared
// with `bahi admin`).
const (
	envHTTPAddr       = "BAHI_HTTP_ADDR"            // listen address; default defaultHTTPAddr
	envAppDatabaseURL = "BAHI_APP_DATABASE_URL"     // connection as bahi_app (RLS applies)
	envStrategy       = "BAHI_CONCURRENCY_STRATEGY" // lock (default) or serializable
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
)

// runServe runs `bahi serve` until SIGINT or SIGTERM.
func runServe(args []string, getenv func(string) string, _, stderr io.Writer) int {
	fs := flag.NewFlagSet("bahi serve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintln(stderr, "Usage: bahi serve")
		_, _ = fmt.Fprintf(stderr, "Environment: %s (required), %s (required), %s (default %s), %s (lock or serializable, default lock).\n",
			envAppDatabaseURL, envKeyPepper, envHTTPAddr, defaultHTTPAddr, envStrategy)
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
//  2. Create the database pool (lazy: no connection yet, so the server
//     starts even if the database is down; /readyz reports that).
//  3. Build the store, the API-key authenticator and the HTTP handler.
//  4. Listen, then serve in a goroutine.
//  5. Wait for ctx to be cancelled or the server to fail.
//  6. Shut down: stop accepting, wait up to shutdownTimeout for in-flight
//     requests, then close the pool.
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

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		// Only a malformed URL fails here. The message does not include
		// the password.
		log.Error("database pool", slog.String("error", err.Error()))
		return exitError
	}
	defer pool.Close()

	st, err := store.New(pool, store.Config{Strategy: store.Strategy(getenv(envStrategy))})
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
			Logger: log,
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
