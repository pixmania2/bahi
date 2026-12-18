package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestHelpListsAllCommands(t *testing.T) {
	for _, flag := range []string{"--help", "-h", "help"} {
		t.Run(flag, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run([]string{flag}, &stdout, &stderr)
			if code != exitOK {
				t.Fatalf("exit code = %d, want %d", code, exitOK)
			}
			for _, name := range []string{"serve", "relay", "verify", "admin"} {
				if !strings.Contains(stdout.String(), name) {
					t.Errorf("help output does not mention %q:\n%s", name, stdout.String())
				}
			}
		})
	}
}

func TestUnimplementedCommandsExitOne(t *testing.T) {
	for _, c := range commands {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run([]string{c.name}, &stdout, &stderr)
			if code != exitError {
				t.Fatalf("exit code = %d, want %d", code, exitError)
			}
			if !strings.Contains(stderr.String(), "not implemented") {
				t.Errorf("stderr = %q, want it to contain %q", stderr.String(), "not implemented")
			}
		})
	}
}

func TestVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"version"}, &stdout, &stderr); code != exitOK {
		t.Fatalf("exit code = %d, want %d", code, exitOK)
	}
	if !strings.HasPrefix(stdout.String(), "bahi ") {
		t.Errorf("stdout = %q, want prefix %q", stdout.String(), "bahi ")
	}
}

func TestUsageErrors(t *testing.T) {
	tests := map[string][]string{
		"no arguments":    nil,
		"unknown command": {"frobnicate"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := run(args, &stdout, &stderr); code != exitUsage {
				t.Fatalf("exit code = %d, want %d", code, exitUsage)
			}
			if !strings.Contains(stderr.String(), "Usage:") {
				t.Errorf("stderr does not show usage:\n%s", stderr.String())
			}
		})
	}
}
