package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// service is a running `bahi serve`.
type service struct {
	url  string // http://host:port
	cmd  *exec.Cmd
	done chan struct{} // closed when the process has ended
}

// startService starts `bahi serve` on a free port and waits until it
// listens. Its log goes to a file, because it has a line for every request.
func startService(ctx context.Context, bahi, logPath string, env ...string) (*service, error) {
	log, err := os.Create(logPath) // #nosec G304 -- in the harness's own temporary directory
	if err != nil {
		return nil, err
	}
	defer func() { _ = log.Close() }() // the child has its own copy
	cmd := exec.Command(bahi, "serve") // #nosec G204 -- the path is the caller's own flag
	cmd.Stderr = log
	// The last value wins, so these override the caller's environment.
	cmd.Env = append(append(os.Environ(), "BAHI_HTTP_ADDR=127.0.0.1:0"), env...)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("bahi serve: %w", err)
	}
	s := &service{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait() // stop reads the result from cmd.ProcessState
		close(s.done)
	}()

	for deadline := time.After(15 * time.Second); ; {
		if addr := listenAddr(logPath); addr != "" {
			s.url = "http://" + addr
			return s, nil
		}
		select {
		case <-time.After(20 * time.Millisecond):
			continue
		case <-s.done:
			err = fmt.Errorf("bahi serve ended before it was listening, see %s", logPath)
		case <-deadline:
			err = fmt.Errorf("bahi serve is not listening, see %s", logPath)
		case <-ctx.Done():
			err = ctx.Err()
		}
		_ = s.stop()
		return nil, err
	}
}

// listenAddr finds the address in the log, "" if it is not there yet.
func listenAddr(logPath string) string {
	raw, err := os.ReadFile(logPath) // #nosec G304 -- see startService
	if err != nil {
		return ""
	}
	for lines := bufio.NewScanner(bytes.NewReader(raw)); lines.Scan(); {
		var entry struct{ Msg, Addr string }
		if json.Unmarshal(lines.Bytes(), &entry) == nil && entry.Msg == "listening" {
			return entry.Addr
		}
	}
	return ""
}

// stop shuts the service down, which makes it send its last metrics. It is
// killed if that takes longer than its own limit of 15 s.
func (s *service) stop() error {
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

// runBahi runs one bahi command to its end and returns its stdout.
func runBahi(ctx context.Context, bahi string, env []string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, bahi, args...) // #nosec G204 -- the path is the caller's own flag
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("bahi %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
