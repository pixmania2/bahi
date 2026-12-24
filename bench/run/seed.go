package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	seedAccounts = 10_000    // the uniform accounts; the hot one comes on top
	seedAmount   = "1000000" // what each account starts with, in minor units
	seedWorkers  = 16
	// bookDate is the business date of every entry. It has no influence on
	// the work, so it is fixed.
	bookDate = "2026-04-01"
)

// seeded is the file that tells the load scripts what is in the database.
type seeded struct {
	Ledger   string   `json:"ledger"`
	Hot      string   `json:"hot"`
	Accounts []string `json:"accounts"`
}

// seed fills the template database through the API, so that its rows are
// what the service itself would write and `bahi verify` accepts them.
//
// Each account gets its own opening entry and not one line in a large entry:
// the load then starts with an entries table of 10,000 rows, on which
// PostgreSQL uses the index from the first request.
func (h *harness) seed(ctx context.Context) error {
	if err := h.db.createTemplate(ctx); err != nil {
		return err
	}
	admin := []string{"BAHI_ADMIN_DATABASE_URL=" + h.db.url("bahi_owner", templateDB)}
	tenant, err := runBahi(ctx, h.bahi, admin, "admin", "create-tenant", "--name", "Benchmark")
	if err != nil {
		return err
	}
	key, err := runBahi(ctx, h.bahi, admin, "admin", "create-key", "--tenant", strings.TrimSpace(tenant),
		"--scopes", "ledger:read,ledger:write", "--label", "bench")
	if err != nil {
		return err
	}
	// The output is "key_id: <id>\nkey: <key>\n".
	_, key, found := strings.Cut(key, "\nkey: ")
	if !found {
		return errors.New("bahi admin create-key printed no key")
	}
	h.key = strings.TrimSpace(key)

	// Seeding needs no durable commits: if the server dies, it starts again.
	srv, err := startService(ctx, h.bahi, filepath.Join(h.tmp, "seed.log"), "OTEL_EXPORTER_OTLP_ENDPOINT=",
		"BAHI_CONCURRENCY_STRATEGY=lock",
		"BAHI_APP_DATABASE_URL="+h.db.url("bahi_app", templateDB, "synchronous_commit=off"))
	if err != nil {
		return err
	}
	data, err := h.fill(ctx, srv.url)
	if err = errors.Join(err, srv.stop()); err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := os.WriteFile(h.accountsPath(), raw, 0o600); err != nil {
		return err
	}
	return h.db.finishTemplate(ctx)
}

func (h *harness) accountsPath() string { return filepath.Join(h.tmp, "accounts.json") }

func (h *harness) fill(ctx context.Context, url string) (seeded, error) {
	type object = map[string]any
	post := func(path, idempotencyKey string, body, into any) error {
		return h.post(ctx, url+path, idempotencyKey, body, into)
	}
	var created struct{ Ledger struct{ ID string } }
	if err := errors.Join(
		post("/v1/assets", "asset", object{"code": "INR", "kind": "currency", "scale": 2}, nil),
		post("/v1/ledgers", "ledger", object{"name": "Benchmark"}, &created)); err != nil {
		return seeded{}, err
	}

	ledger := created.Ledger.ID

	// The accounts, in the largest requests the API takes. First come the
	// sources of the opening balances, one per worker so that the workers do
	// not wait for each other, then the hot account. No flags: a limit would
	// refuse entries and change the workload.
	const (
		batch = 1000
		total = seedWorkers + 1 + seedAccounts
	)
	var ids []string
	for first := 0; first < total; first += batch {
		var accounts []object
		for i := first; i < min(first+batch, total); i++ {
			code := fmt.Sprintf("A%05d", i)
			accounts = append(accounts, object{"code": code, "name": "Account " + code, "type": "asset", "asset": "INR", "flags": []string{}})
		}
		var answer struct{ Accounts []struct{ ID string } }
		if err := post("/v1/accounts", fmt.Sprintf("accounts-%d", first), object{"ledger_id": ledger, "accounts": accounts}, &answer); err != nil {
			return seeded{}, err
		}
		for _, a := range answer.Accounts {
			ids = append(ids, a.ID)
		}
	}
	if len(ids) != total {
		return seeded{}, fmt.Errorf("got %d account ids, want %d", len(ids), total)
	}
	sources, funded := ids[:seedWorkers], ids[seedWorkers:]

	var wg sync.WaitGroup
	errs := make([]error, seedWorkers)
	for w := range seedWorkers {
		wg.Go(func() {
			for i := w; i < len(funded) && errs[w] == nil; i += seedWorkers {
				errs[w] = post("/v1/entries", fmt.Sprintf("open-%d", i), object{
					"ledger_id": ledger, "mode": "post", "effective_date": bookDate,
					"lines": []object{
						{"account_id": funded[i], "direction": "debit", "amount_minor": seedAmount},
						{"account_id": sources[w], "direction": "credit", "amount_minor": seedAmount},
					},
				}, nil)
			}
		})
	}
	wg.Wait()
	return seeded{Ledger: ledger, Hot: funded[0], Accounts: funded[1:]}, errors.Join(errs...)
}

// post sends one request that must answer 201. into may be nil.
func (h *harness) post(ctx context.Context, url, idempotencyKey string, body, into any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusCreated {
		return fmt.Errorf("POST %s: status %d: %s", req.URL.Path, resp.StatusCode, answer)
	}
	if into == nil {
		return nil
	}
	return json.Unmarshal(answer, into)
}
