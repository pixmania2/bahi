// Package reqinfo carries per-request identifiers (request id, trace id,
// tenant id) through the request context, and adds them to every log line
// written with a context.
//
// It is a leaf package so that problem, auth and middleware can all use it
// without importing each other.
package reqinfo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"

	"go.opentelemetry.io/otel/trace"
)

// Info is what Bahi knows about the request being served.
//
// The middleware stores a pointer in the context once, at the start of the
// request. Later steps (authentication) fill in TenantID through the same
// pointer, so the access log written on the way out sees it even though the
// context it holds was created before authentication ran.
type Info struct {
	RequestID string // fresh for every request; echoed in the X-Request-Id header
	TraceID   string // 32 lowercase hex digits, from traceparent or fresh
	// Traceparent is the incoming W3C header when it was valid, else empty.
	// W3-01 copies it into the emitted event (contract: traceparent).
	Traceparent string
	TenantID    string // set after authentication; empty before
}

type contextKey struct{}

// With returns a copy of ctx that carries info.
func With(ctx context.Context, info *Info) context.Context {
	return context.WithValue(ctx, contextKey{}, info)
}

// From returns the Info stored by With, or nil.
func From(ctx context.Context) *Info {
	info, _ := ctx.Value(contextKey{}).(*Info)
	return info
}

// SetTenant records the authenticated tenant for the request log. It does
// nothing when ctx carries no Info (for example in a unit test).
func SetTenant(ctx context.Context, tenantID string) {
	if info := From(ctx); info != nil {
		info.TenantID = tenantID
	}
}

// ParseTraceparent returns the trace id of a W3C traceparent header
// (https://www.w3.org/TR/trace-context/#traceparent-header) and whether the
// header is valid. It accepts exactly the contract's pattern
// ^[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$ and also rejects what
// the W3C spec forbids: version ff, an all-zero trace id and an all-zero
// parent id.
func ParseTraceparent(h string) (traceID string, ok bool) {
	// 2 + 1 + 32 + 1 + 16 + 1 + 2 = 55 characters.
	if len(h) != 55 || h[2] != '-' || h[35] != '-' || h[52] != '-' {
		return "", false
	}
	version, trace, parent, flags := h[0:2], h[3:35], h[36:52], h[53:55]
	for _, part := range []string{version, trace, parent, flags} {
		if !lowerHex(part) {
			return "", false
		}
	}
	if version == "ff" || allZero(trace) || allZero(parent) {
		return "", false
	}
	return trace, true
}

// Parent returns the caller's span from the traceparent header, or the zero
// value if the request had no valid one.
func (i *Info) Parent() trace.SpanContext {
	h := i.Traceparent
	if h == "" {
		return trace.SpanContext{}
	}
	// ParseTraceparent has checked the header, so these cannot fail.
	traceID, _ := trace.TraceIDFromHex(h[3:35])
	spanID, _ := trace.SpanIDFromHex(h[36:52])
	flags, _ := hex.DecodeString(h[53:55])
	return trace.NewSpanContext(trace.SpanContextConfig{
		TraceID: traceID, SpanID: spanID, Remote: true,
		TraceFlags: trace.TraceFlags(flags[0]) & trace.FlagsSampled, // the other bits are not for us
	})
}

// NewTraceID returns a random trace id in the W3C form: 16 random bytes as
// 32 lowercase hex digits.
func NewTraceID() string {
	var b [16]byte
	// crypto/rand.Read never returns an error (Go 1.24 and later); it
	// crashes the program instead if the system has no randomness.
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func lowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func allZero(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return false
		}
	}
	return true
}

// LogHandler wraps h so that every record logged with a context that
// carries an Info gets request_id and trace_id attributes, plus tenant_id
// once it is known. Records logged without a context (log.Info instead of
// log.InfoContext) pass through unchanged.
func LogHandler(h slog.Handler) slog.Handler { return logHandler{h} }

type logHandler struct{ slog.Handler }

func (h logHandler) Handle(ctx context.Context, r slog.Record) error {
	if info := From(ctx); info != nil {
		r.AddAttrs(slog.String("request_id", info.RequestID), slog.String("trace_id", info.TraceID))
		if info.TenantID != "" {
			r.AddAttrs(slog.String("tenant_id", info.TenantID))
		}
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs and WithGroup must return the wrapper again, or loggers derived
// with log.With(...) would lose the request attributes.
func (h logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return logHandler{h.Handler.WithAttrs(attrs)}
}

func (h logHandler) WithGroup(name string) slog.Handler {
	return logHandler{h.Handler.WithGroup(name)}
}
