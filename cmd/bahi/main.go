// Command bahi is the single Bahi binary. Each run mode is a sub-command
// (design §5): serve, relay, verify, purge and admin. A mode that is not built yet
// prints "not implemented" and exits 1; later issues fill them in.
package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
)

// version is the release version. It is "dev" for local builds and is set
// at link time for releases, for example:
//
//	go build -ldflags "-X main.version=v0.1.0" ./cmd/bahi
var version = "dev"

// Exit codes. 2 is the usual Unix code for a usage error.
const (
	exitOK    = 0
	exitError = 1
	exitUsage = 2
)

// command is one sub-command of the binary.
type command struct {
	name    string
	summary string
	issue   string // backlog issue or milestone that implements it
	// run is the implementation; nil means "not implemented yet".
	run func(args []string, getenv func(string) string, stdout, stderr io.Writer) int
}

// commands lists the run modes in the order --help shows them.
var commands = []command{
	{name: "serve", summary: "run the HTTP API", issue: "W2-02", run: runServe},
	{name: "relay", summary: "publish outbox rows to the event bus", issue: "milestone M2"},
	{name: "verify", summary: "run the ledger invariant checks (read-only)", issue: "W4-03", run: runVerify},
	{name: "purge", summary: "delete idempotency keys older than 7 days", issue: "M2-11", run: runPurge},
	{name: "admin", summary: "create tenants and API keys", issue: "W2-01", run: runAdmin},
}

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

// run holds all of main's logic so tests can call it with their own
// arguments, environment and output buffers and check the exit code, without
// starting a process. main only wires it to the real os.Args, os.Getenv,
// stdout, stderr and exit.
func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitUsage
	}

	switch name := args[0]; name {
	case "-h", "-help", "--help", "help":
		usage(stdout)
		return exitOK
	case "version", "--version":
		_, _ = fmt.Fprintf(stdout, "bahi %s (%s)\n", version, runtime.Version())
		return exitOK
	default:
		for _, c := range commands {
			if c.name == name {
				if c.run != nil {
					return c.run(args[1:], getenv, stdout, stderr)
				}
				_, _ = fmt.Fprintf(stderr, "bahi %s: not implemented (see %s)\n", c.name, c.issue)
				return exitError
			}
		}
		_, _ = fmt.Fprintf(stderr, "bahi: unknown command %q\n\n", name)
		usage(stderr)
		return exitUsage
	}
}

// usage writes the help text to w.
func usage(w io.Writer) {
	_, _ = fmt.Fprintln(w, "Bahi is a double-entry ledger service.")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "Usage:")
	_, _ = fmt.Fprintln(w, "  bahi <command> [flags]")
	_, _ = fmt.Fprintln(w)
	_, _ = fmt.Fprintln(w, "Commands:")
	for _, c := range commands {
		_, _ = fmt.Fprintf(w, "  %-8s %s\n", c.name, c.summary)
	}
	_, _ = fmt.Fprintf(w, "  %-8s %s\n", "version", "print the version")
	_, _ = fmt.Fprintf(w, "  %-8s %s\n", "help", "show this help")
}
