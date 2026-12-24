// Command bahi-demo plays a small trading business through Bahi from an
// empty tenant to a verified ledger (`make demo`). All data is synthetic.
//
// It is an outside caller: it runs the bahi binary for the operator's part
// (create a tenant and a key, serve, verify) and does everything else through
// the public HTTP API. It never opens a database connection itself.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

// timeout bounds the whole demo, so that a hang fails CI quickly.
const timeout = 2 * time.Minute

const scopes = "ledger:read,ledger:write,ledger:close"

func main() {
	bahi := flag.String("bahi", "./bin/bahi", "path of the bahi binary")
	flag.Parse()

	// The first Ctrl-C or SIGTERM cancels ctx, which stops the scenario.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	err := demo(ctx, *bahi, os.Stdout)
	cancel()
	stop()
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "\nbahi-demo: %v\n", err)
		os.Exit(1)
	}
}

// demo runs every step. Steps:
//  1. Create a tenant and an API key with `bahi admin`.
//  2. Start `bahi serve` on a free port.
//  3. Play the scenario through the API.
//  4. Stop the server, and check that it stopped cleanly.
//  5. Run `bahi verify` for the tenant.
func demo(ctx context.Context, bahi string, out io.Writer) error {
	_, _ = fmt.Fprintln(out, "Bahi demo: Acme Traders Pvt Ltd, an invented business. Amounts are in rupees.")

	heading(out, "Tenant and API key (operator command)")
	// Tenant names are unique, so each run gets a random suffix.
	tenant, err := runBahi(ctx, bahi, "admin", "create-tenant", "--name", "Acme Traders Pvt Ltd (demo "+rand.Text()[:8]+")")
	if err != nil {
		return fmt.Errorf("%w\nIs the database up and migrated? Run: make up && make migrate", err)
	}
	tenant = strings.TrimSpace(tenant)
	_, _ = fmt.Fprintf(out, "  ok   bahi admin create-tenant     tenant %s\n", tenant)
	keyOutput, err := runBahi(ctx, bahi, "admin", "create-key", "--tenant", tenant, "--scopes", scopes, "--label", "demo")
	if err != nil {
		return err
	}
	// The output is "key_id: <id>\nkey: <key>\n".
	_, key, found := strings.Cut(keyOutput, "\nkey: ")
	if !found {
		return errors.New("bahi admin create-key printed no key")
	}
	_, _ = fmt.Fprintf(out, "  ok   bahi admin create-key        scopes %s\n", scopes)

	srv, err := startServer(ctx, bahi)
	if err != nil {
		return err
	}
	err = runScenario(ctx, &client{base: "http://" + srv.addr, key: strings.TrimSpace(key), out: out})
	// Stop the server whatever happened, and report the first problem.
	if stopErr := srv.stop(); err == nil {
		err = stopErr
	}
	if err != nil {
		return fmt.Errorf("%w\n\nLast lines of the server log:\n%s", err, srv.logTail())
	}

	heading(out, "bahi verify (this tenant)")
	report, err := runBahi(ctx, bahi, "verify", "--tenant", tenant)
	for l := range strings.Lines(report) {
		_, _ = fmt.Fprint(out, "  ", l)
	}
	return err
}

// runBahi runs one bahi command to its end and returns its stdout. If it
// fails, the error holds its stderr.
func runBahi(ctx context.Context, bahi string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bahi, args...) // #nosec G204 -- the path is the caller's own flag
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("bahi %s: %w: %s", strings.Join(args[:min(2, len(args))], " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// server is a running `bahi serve`.
type server struct {
	addr string
	cmd  *exec.Cmd
	log  []string      // written by the reading goroutine; read only after done
	done chan struct{} // closed when the process has ended and log is complete
}

// startServer starts `bahi serve` on a free port of this machine and waits
// until it listens. The server logs the address it got as JSON on stderr.
func startServer(ctx context.Context, bahi string) (*server, error) {
	// Not CommandContext: that would kill the server on Ctrl-C, and stop
	// shuts it down in order.
	cmd := exec.Command(bahi, "serve") // #nosec G204 -- the path is the caller's own flag
	// The last value wins, so this overrides BAHI_HTTP_ADDR from .env. Port
	// 0 lets the system pick, so the demo also runs beside a `bahi serve`.
	cmd.Env = append(os.Environ(), "BAHI_HTTP_ADDR=127.0.0.1:0")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("bahi serve: %w", err)
	}

	s := &server{cmd: cmd, done: make(chan struct{})}
	listening := make(chan string, 1)
	go func() {
		defer close(s.done)
		for lines := bufio.NewScanner(stderr); lines.Scan(); {
			s.log = append(s.log, lines.Text())
			var entry struct{ Msg, Addr string }
			if json.Unmarshal(lines.Bytes(), &entry) == nil && entry.Msg == "listening" {
				listening <- entry.Addr
			}
		}
		_ = cmd.Wait() // stop reads the result from cmd.ProcessState
	}()

	select {
	case s.addr = <-listening:
		return s, nil
	case <-s.done:
		return nil, fmt.Errorf("bahi serve ended before it was listening:\n%s", s.logTail())
	case <-ctx.Done():
		_ = s.stop()
		return nil, ctx.Err()
	}
}

// stop asks the server to shut down and waits for it. A server that needs
// longer than its own shutdown limit (15 s) is killed.
func (s *server) stop() error {
	_ = s.cmd.Process.Signal(syscall.SIGTERM) // fails only if it already ended
	select {
	case <-s.done:
	case <-time.After(20 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
	}
	if !s.cmd.ProcessState.Success() {
		return fmt.Errorf("bahi serve: %s", s.cmd.ProcessState)
	}
	return nil
}

// logTail returns the last lines of the server log. Call it only after done.
func (s *server) logTail() string {
	return strings.Join(s.log[max(0, len(s.log)-10):], "\n")
}
