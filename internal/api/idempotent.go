package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/pixmania2/bahi/internal/api/auth"
	"github.com/pixmania2/bahi/internal/api/middleware"
	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/ledger"
	"github.com/pixmania2/bahi/internal/store"
)

// idempotency describes r for the store. canonical is the validated request,
// a struct whose encoding does not depend on how the client wrote it: member
// order, white space and the case of UUIDs make no difference (ADR-0003). The
// path is lower-cased for the last of these: its only part that a client can
// write in two ways is an id.
//
// Keys live for 7 days, so changing the encoding makes retries that span a
// deployment fail with idempotency-key-reused. TestRequestHash pins it.
func idempotency(r *http.Request, tenant uuid.UUID, canonical any) (store.Idempotency, error) {
	body, err := json.Marshal(canonical)
	if err != nil {
		return store.Idempotency{}, fmt.Errorf("encode canonical request: %w", err)
	}
	// Neither a method nor an escaped path can contain a line break, so the
	// three parts cannot run into each other.
	text := r.Method + "\n" + strings.ToLower(r.URL.EscapedPath()) + "\n" + string(body)
	return store.Idempotency{
		Tenant: tenant,
		Key:    r.Header.Get(middleware.HeaderIdempotencyKey), // checked by the middleware
		Hash:   sha256.Sum256([]byte(text)),
	}, nil
}

// creationRenderer renders the outcome of creating a T: 201 with the body that
// toBody makes of it, or the business failure.
func creationRenderer[T any](ctx context.Context, toBody func(T) any) store.Renderer[T] {
	return store.Renderer[T]{
		Created: func(created T) (store.Response, error) { return jsonResponse(http.StatusCreated, toBody(created)) },
		Failure: func(err error) (store.Response, bool) { return businessFailure(ctx, err) },
	}
}

// writeOutcome answers a mutation: the stored response, new or replayed, or
// the problem for an error that is not remembered.
func (h *handlers) writeOutcome(w http.ResponseWriter, r *http.Request, op string, resp store.Response, err error) {
	var system ledger.ErrSystemOnly
	switch {
	case errors.Is(err, store.ErrKeyReused):
		problem.Write(w, r, problem.IdempotencyKeyReused, "This Idempotency-Key was used for a different request.", nil)
	case errors.Is(err, store.ErrKeyInProgress):
		problem.Write(w, r, problem.IdempotencyKeyInProgress,
			"Another request with this Idempotency-Key is being processed. Retry later with the same key.", nil)
	case errors.As(err, &system):
		subject, _ := origin(r.Context())
		h.log.InfoContext(r.Context(), "authorization failed",
			slog.String("subject", subject), slog.String("scope", auth.ScopeLedgerSystem))
		problem.Write(w, r, problem.Forbidden,
			"Line "+strconv.Itoa(system.Line)+" is on a SYSTEM_ONLY account, and this API key lacks the scope "+auth.ScopeLedgerSystem+".",
			map[string]any{"account_id": system.Account.String(), "line_no": system.Line})
	case isNotFound(err):
		problem.Write(w, r, problem.NotFound, notFoundDetail, nil)
	case errors.Is(err, store.ErrLockTimeout), errors.Is(err, store.ErrRetriesExhausted):
		h.log.WarnContext(r.Context(), "gave up on a busy ledger", slog.String("op", op), slog.String("error", err.Error()))
		w.Header().Set("Retry-After", "1")
		problem.Write(w, r, problem.RetryExhausted, "The ledger is busy. Nothing was stored. Retry with the same Idempotency-Key.", nil)
	case err != nil:
		h.internal(w, r, op, err)
	default:
		contentType := "application/json"
		if resp.Status >= 400 {
			contentType = problem.ContentType
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "no-store")
		if resp.Replayed {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		w.WriteHeader(resp.Status)
		_, _ = w.Write(resp.Body)
	}
}
