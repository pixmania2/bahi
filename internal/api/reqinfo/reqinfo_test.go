package reqinfo

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestParseTraceparent(t *testing.T) {
	const trace = "4bf92f3577b34da6a3ce929d0e0e4736"
	valid := "00-" + trace + "-00f067aa0ba902b7-01"
	if got, ok := ParseTraceparent(valid); !ok || got != trace {
		t.Errorf("valid header: %q, %v", got, ok)
	}
	for _, h := range []string{
		"",
		"00-" + trace + "-00f067aa0ba902b7", // short
		"00-" + trace + "-00f067aa0ba902b7-01-extra",            // long
		"00-" + strings.ToUpper(trace) + "-00f067aa0ba902b7-01", // uppercase
		"ff-" + trace + "-00f067aa0ba902b7-01",                  // version ff
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-" + trace + "-0000000000000000-01",
		"00_" + trace + "-00f067aa0ba902b7-01",
		"0g-" + trace + "-00f067aa0ba902b7-01",
	} {
		if _, ok := ParseTraceparent(h); ok {
			t.Errorf("accepted %q", h)
		}
	}
}

func TestNewTraceID(t *testing.T) {
	a, b := NewTraceID(), NewTraceID()
	if len(a) != 32 || !lowerHex(a) || a == b {
		t.Errorf("trace ids %q %q", a, b)
	}
}

func TestLogHandler(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(LogHandler(slog.NewJSONHandler(&buf, nil))).With("component", "x")
	info := &Info{RequestID: "r1", TraceID: "t1"}
	ctx := With(context.Background(), info)

	log.InfoContext(ctx, "before")
	SetTenant(ctx, "tenant-1")
	log.InfoContext(ctx, "after")
	log.InfoContext(context.Background(), "no info")
	SetTenant(context.Background(), "ignored") // must not panic

	out := buf.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("lines: %q", out)
	}
	if !strings.Contains(lines[0], `"request_id":"r1"`) || !strings.Contains(lines[0], `"trace_id":"t1"`) ||
		strings.Contains(lines[0], "tenant_id") || !strings.Contains(lines[0], `"component":"x"`) {
		t.Errorf("line 1: %s", lines[0])
	}
	if !strings.Contains(lines[1], `"tenant_id":"tenant-1"`) {
		t.Errorf("line 2: %s", lines[1])
	}
	if strings.Contains(lines[2], "request_id") {
		t.Errorf("line 3: %s", lines[2])
	}
}
