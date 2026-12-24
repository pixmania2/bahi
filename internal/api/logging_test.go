package api

import (
	"context"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pixmania2/bahi/internal/api/problem"
	"github.com/pixmania2/bahi/internal/api/reqinfo"
	"github.com/pixmania2/bahi/internal/store"
	"github.com/pixmania2/bahi/internal/testdb"
)

// W5-03, threat T7: narration, external ids and account codes stay out of the
// logs.

// The strings that must never be logged. They are plain ASCII, so JSON
// encoding cannot disguise them.
const (
	markedNarration = "Zebra-narration-for-Asha"
	markedExternal  = "zebra-ext-0042"
	markedCode      = "ZEBRA-CODE-77"
)

// captureLogs returns a logger built like the one in `bahi serve`, and
// everything it writes. Go's two default loggers write there too for the
// length of the test, so a stray log.Print or slog.Info is caught as well.
func captureLogs(t *testing.T) (*slog.Logger, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	logger := slog.New(reqinfo.LogHandler(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	oldDefault, oldWriter, oldFlags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(logger) // also redirects package log
	t.Cleanup(func() {
		slog.SetDefault(oldDefault)
		log.SetOutput(oldWriter)
		log.SetFlags(oldFlags)
	})
	return logger, logs
}

// text returns everything written so far.
func (b *syncBuffer) text() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// wantUnmarked fails the test if a marked string is anywhere in the log.
func wantUnmarked(t *testing.T, logs *syncBuffer) {
	t.Helper()
	text := strings.ToLower(logs.text())
	for _, s := range []string{markedNarration, markedExternal, markedCode} {
		if strings.Contains(text, strings.ToLower(s)) {
			t.Errorf("%q is in the log:\n%s", s, logs.text())
		}
	}
}

// wantRequestLine requires exactly one access-log line with this trace id,
// and checks what it says.
func wantRequestLine(t *testing.T, logs *syncBuffer, traceID, tenant, route string, status int) {
	t.Helper()
	n := 0
	// The line is written after the response, so it can arrive a little late.
	for deadline := time.Now().Add(2 * time.Second); n == 0 && time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		for _, l := range logs.lines(t) {
			if l["msg"] != "request" || l["trace_id"] != traceID {
				continue
			}
			n++
			if l["tenant_id"] != tenant || l["route"] != route || l["status"] != float64(status) {
				t.Errorf("log line %v, want tenant %s, route %s, status %d", l, tenant, route, status)
			}
		}
	}
	if n != 1 {
		t.Errorf("%d access-log lines for trace %s, want 1", n, traceID)
	}
}

// Threat T7: every kind of answer the posting path gives, success or
// failure, with the marked strings in the request. Failures matter most, because
// that is where code is tempted to log what it was given.
func TestLogsCarryNoNarration(t *testing.T) {
	b := newBooks(t)
	logger, logs := captureLogs(t)
	b.srv = newChartServer(t, logger)

	ok[createAccountsResponse](b.client, http.MethodPost, "/v1/accounts",
		accountsBody(b.ledger, acct(markedCode)), http.StatusCreated)

	const describe = `"description":"` + markedNarration + `",`
	ref := func(id string) string {
		return describe + `"external_ref":{"system":"munshi","id":"` + id + `"},`
	}
	entry := func(extra, credit string, amount int) string {
		return b.body(extra, line(markedCode, "debit", amount), line(credit, "credit", amount))
	}
	action := `{"effective_date":"2026-04-09","description":"` + markedNarration + `"}`

	// send makes one request with its own trace id and checks the answer and
	// its log line. path is the route pattern with id for {entry_id}.
	send := func(name, key, route, id, body string, status int) *http.Response {
		t.Helper()
		traceID := reqinfo.NewTraceID()
		resp := do(t, b.srv, http.MethodPost, strings.Replace(route, "{entry_id}", id, 1), body, map[string]string{
			"Authorization": "Bearer " + b.tenant.String() + "/" + b.scopes, "Idempotency-Key": key,
			"traceparent": "00-" + traceID + "-00f067aa0ba902b7-01",
		})
		if resp.StatusCode != status {
			t.Fatalf("%s: status %d, want %d: %s", name, resp.StatusCode, status, bodyText(t, resp))
		}
		wantRequestLine(t, logs, traceID, b.tenant.String(), route, status)
		return resp
	}
	const entries = "/v1/entries"

	posted := readEntry(t, send("post", "k1", entries, "", entry(ref(markedExternal), "4000", 5), 201), 201)
	send("replay", "k1", entries, "", entry(ref(markedExternal), "4000", 5), 201)
	send("key reused", "k1", entries, "", entry(ref(markedExternal), "4000", 6), 409)
	send("duplicate reference", "k2", entries, "", entry(ref(markedExternal), "4000", 5), 409)
	send("unknown account", "k3", entries, "", b.body(describe, line("1000", "debit", 1), line(markedCode+"X", "credit", 1)), 422)
	send("unbalanced", "k4", entries, "", b.body(describe, line(markedCode, "debit", 1), line("4000", "credit", 2)), 422)
	send("limit exceeded", "k5", entries, "", b.body(describe, line("2000", "debit", 9), line(markedCode, "credit", 9)), 409)
	send("invalid fields", "k6", entries, "", entry(ref(markedExternal+`\u0000`), markedCode+" ", 1), 400)
	send("unknown field", "k6", entries, "", entry(`"`+markedNarration+`":"`+markedExternal+`",`, "4000", 1), 400)
	send("broken JSON", "k6", entries, "", entry(ref(markedExternal), "4000", 1)+markedNarration, 400)

	pending := strings.Replace(entry(describe, "4000", 7), `"mode":"post"`, `"mode":"pending"`, 1)
	first := readEntry(t, send("reserve", "k7", entries, "", pending, 201), 201)
	second := readEntry(t, send("reserve", "k8", entries, "", pending, 201), 201)
	send("commit", "k9", entries+"/{entry_id}/commit", first.ID, action, 201)
	send("void", "k10", entries+"/{entry_id}/void", second.ID, `{"description":"`+markedNarration+`"}`, 201)
	send("reverse", "k11", entries+"/{entry_id}/reverse", posted.ID, action, 201)
	send("reverse, not found", "k12", entries+"/{entry_id}/reverse", markedExternal, action, 404)

	wantUnmarked(t, logs)
}

// Threat T7, the internal error: a database error has more fields than its
// message, and DETAIL is where PostgreSQL puts row values. The 500's log line
// must carry the message and not the detail.
//
// PostgreSQL itself leaves the row out of DETAIL for a table with row-level
// security, so today a failed constraint would leak nothing even if the code
// logged DETAIL. This test does not lean on that: it adds a trigger that puts
// the narration and the external id there, in a database of its own.
func TestLogsCarryNoDatabaseDetail(t *testing.T) {
	ctx := context.Background()
	urls := testdb.NewDatabase(t, "log_hygiene")
	pool := func(role testdb.Role) *pgxpool.Pool {
		p, err := pgxpool.New(ctx, urls[role])
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	owner := pool(testdb.Owner)
	c := client{t: t, tenant: uuid.Must(uuid.NewV7()), scopes: "ledger:read,ledger:write"}
	if _, err := owner.Exec(ctx, `insert into tenants (id, name) values ($1, 'log hygiene')`, c.tenant); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `
		create function planted_failure() returns trigger language plpgsql as $$
		begin
			raise exception 'planted failure' using detail = concat_ws(' ', new.description, new.external_id);
		end $$;
		create trigger planted_failure before insert on entries for each row execute function planted_failure()`); err != nil {
		t.Fatal(err)
	}

	logger, logs := captureLogs(t)
	st, err := store.New(pool(testdb.App), store.Config{})
	if err != nil {
		t.Fatal(err)
	}
	c.srv = httptest.NewServer(NewHandler(Config{
		Logger: logger, Auth: chartAuth{},
		Ready:  func(context.Context) error { return nil },
		Routes: Routes(st, logger),
	}))
	t.Cleanup(c.srv.Close)

	c.registerINR()
	ledgerID := c.newLedger("Books", "").Ledger.ID
	ok[createAccountsResponse](c, http.MethodPost, "/v1/accounts",
		accountsBody(ledgerID, acct(markedCode), acct("4000")), http.StatusCreated)

	b := books{client: c, ledger: ledgerID}
	resp := b.post("k", b.body(`"description":"`+markedNarration+`","external_ref":{"system":"munshi","id":"`+markedExternal+`"},`,
		line(markedCode, "debit", 1), line("4000", "credit", 1)))
	checkProblem(t, resp, problem.Internal)

	// Without this the test could pass because nothing was logged at all.
	if !strings.Contains(logs.text(), "planted failure") {
		t.Errorf("the log does not carry the database's message:\n%s", logs.text())
	}
	wantUnmarked(t, logs)
}
