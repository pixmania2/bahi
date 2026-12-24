package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.opentelemetry.io/otel/attribute"

	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/telemetry/telemetrytest"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W6-02 acceptance tests: what a request reports, through the real handler,
// store and database.

// newRecordedBooks is newBooks with everything recorded in rec.
func newRecordedBooks(t *testing.T) (books, *telemetrytest.Recorder) {
	t.Helper()
	b := newBooks(t)
	rec := telemetrytest.New(t)
	pool, err := store.NewPool(context.Background(), testdb.PoolConfig(t, testdb.App), rec.Telemetry)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	st, err := store.New(pool, store.Config{Strategy: store.Strategy(os.Getenv("BAHI_CONCURRENCY_STRATEGY")), Telemetry: rec.Telemetry})
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	b.srv = httptest.NewServer(NewHandler(Config{
		Logger: log, Telemetry: rec.Telemetry, Auth: chartAuth{},
		Ready:  func(context.Context) error { return nil },
		Routes: Routes(st, log),
	}))
	t.Cleanup(b.srv.Close) // runs before pool.Close
	return b, rec
}

func TestOnePostIsMeasuredOnce(t *testing.T) {
	b, rec := newRecordedBooks(t)
	b.mustPost("k", b.transfer("1000", "4000", 100))
	b.srv.Close() // waits for the handler, which records after it has answered
	if n := rec.Count("bahi_http_request_duration_seconds",
		attribute.String("route", "/v1/entries"), attribute.String("method", "POST"), attribute.Int("status", 201)); n != 1 {
		t.Errorf("%d requests measured, want 1: %+v", n, rec.Points())
	}
	root := rec.Spans("POST /v1/entries")
	tx := rec.Spans("tx")
	if len(root) != 1 || len(tx) == 0 || tx[0].Parent().SpanID() != root[0].SpanContext().SpanID() {
		t.Errorf("%d request spans and %d tx spans, want tx below the request", len(root), len(tx))
	}
}

// The complete list of metrics and their labels. A new label needs a bounded
// set of values: every value is a time series of its own.
var allowedLabels = map[string][]string{
	"bahi_http_request_duration_seconds":  {"method", "route", "status"},
	"bahi_tx_retries_total":               {"reason", "strategy"},
	"bahi_tx_retry_exhausted_total":       {"strategy"},
	"bahi_tx_deadlocks_total":             {"strategy"},
	"bahi_lock_wait_seconds":              {"lock"},
	"bahi_idempotent_replays_total":       {},
	"bahi_db_pool_in_use":                 {},
	"bahi_db_pool_acquire_wait_seconds":   {},
	"bahi_db_pool_acquire_timeouts_total": {},
}

var uuidText = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-`)

func TestLabels(t *testing.T) {
	b, rec := newRecordedBooks(t)
	b.scopes += ",ledger:close"
	headers := func(key string) map[string]string {
		return map[string]string{"Authorization": "Bearer " + b.tenant.String() + "/" + b.scopes, "Idempotency-Key": key}
	}
	entry := b.body(`"description":"`+markedNarration+`",`, line("1000", "debit", 100), line("4000", "credit", 100))
	e := b.mustPost("k", entry)
	b.post("k", entry)                               // replayed
	b.post("poor", b.transfer("2000", "4000", 1000)) // refused by the limit
	for _, r := range [][3]string{
		{"GET", "/v1/entries/" + e.ID, ""},
		{"GET", "/v1/accounts/" + b.accounts["1000"] + "/balance", ""},
		{"POST", "/v1/entries/" + e.ID + "/reverse", `{"effective_date":"2026-04-02"}`},
		{"POST", "/v1/ledgers/" + b.ledger.String() + "/close", `{"closed_through":"2026-04-30"}`},
		{"GET", "/v1/nothing/" + e.ID, ""},
		{"BREW", "/v1/entries", ""},
	} {
		do(t, b.srv, r[0], r[1], r[2], headers(r[0]+r[1]))
	}
	b.srv.Close()

	seen := map[string]bool{}
	for _, p := range rec.Points() {
		seen[p.Metric] = true
		var keys []string
		for _, l := range p.Labels.ToSlice() { // sorted by key
			keys = append(keys, string(l.Key))
			if uuidText.MatchString(l.Value.String()) {
				t.Errorf("%s has an id in the label %s=%s", p.Metric, l.Key, l.Value.String())
			}
		}
		want, known := allowedLabels[p.Metric]
		if !known || !slices.Equal(keys, want) {
			t.Errorf("%s has the labels %q, want %q", p.Metric, keys, want)
		}
	}
	if len(seen) != len(allowedLabels) {
		t.Errorf("metrics seen: %v, want all of the list", seen)
	}

	// Threat T7: spans hold no ids and nothing from the request either.
	for _, s := range rec.Spans("") {
		text := s.Name() + s.Status().Description
		for _, a := range s.Attributes() {
			text += " " + a.Value.String()
		}
		if uuidText.MatchString(text) || strings.Contains(text, markedNarration) || len(s.Events()) != 0 {
			t.Errorf("span with text from the request: %s, events %v", text, s.Events())
		}
	}
	if len(rec.Spans("POST /v1/entries/{entry_id}/reverse")) != 1 {
		t.Error("no span for the reversal")
	}
}

// The dashboard asks only for metrics that exist, so that renaming one cannot
// leave an empty panel behind.
func TestDashboardUsesKnownMetrics(t *testing.T) {
	raw, err := os.ReadFile("../../deploy/grafana/bahi-m1.json")
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) {
		t.Fatal("the dashboard is not valid JSON")
	}
	used := map[string]bool{}
	for _, name := range regexp.MustCompile(`\bbahi_\w+`).FindAllString(string(raw), -1) {
		// Prometheus stores a histogram as three metrics with these endings.
		for _, ending := range []string{"_bucket", "_count", "_sum"} {
			name = strings.TrimSuffix(name, ending)
		}
		used[name] = true
		if _, ok := allowedLabels[name]; !ok {
			t.Errorf("the dashboard uses the unknown metric %s", name)
		}
	}
	if len(used) < 6 {
		t.Errorf("found only %d metrics in the dashboard: %v", len(used), used)
	}
}
