package concurrency

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The six scenarios of spec W5-01, section 2. They never run in parallel:
// the deadlock counter covers the whole database (R5).

// date is the effective date of every entry outside scenario 6.
const date = "2026-03-15"

const limitDebits = "DEBITS_MUST_NOT_EXCEED_CREDITS"

// Scenario 1: hot limited account. Exactly the funded amount gets through,
// every worker is refused exactly once, and the wallet ends at 0. Each round
// uses new accounts; rounds repeat until the duration is up (R1).
func TestHotLimitedAccount(t *testing.T) {
	const fund = 1000
	e := newEnv(t, *workers)
	deadline := time.Now().Add(*duration)
	for round := 0; round == 0 || time.Now().Before(deadline); round++ {
		got := hotRound(e, round, fund)
		if got.accepted != fund {
			t.Errorf("round %d: %d debits accepted, want %d", round, got.accepted, fund)
		}
		if got.refused != *workers {
			t.Errorf("round %d: %d refusals, want one per worker (%d)", round, got.refused, *workers)
		}
		if a := e.available(got.wallet); a != "0" {
			t.Errorf("round %d: available %s, want 0", round, a)
		}
	}
	e.finish()
}

// hot is the outcome of one round of scenario 1.
type hot struct {
	wallet             account
	accepted, refused  int // 201, and 409 limit-exceeded
	unnamed, otherwise int // limit refusals without account_id; any other answer
}

// hotRound funds a new wallet with fund and lets every worker debit 1 from it
// until its first refusal.
func hotRound(e *env, round int, fund int64) hot {
	wallet := e.accounts(fmt.Sprintf("wallet%d", round), 1, limitDebits)[0]
	bank := e.accounts(fmt.Sprintf("bank%d", round), 1)[0]
	e.must("fund", e.send("POST", "/v1/entries", fmt.Sprintf("fund-%d", round), e.entryBody("post", date, bank, wallet, fund)), "201")

	out := hot{wallet: wallet}
	var mu sync.Mutex
	giveUp := time.Now().Add(time.Minute) // a broken store might never refuse
	e.run(*workers, func(w int, _ *rand.Rand) {
		for i := 0; ; i++ {
			a := e.send("POST", "/v1/entries", fmt.Sprintf("hot-%d-%d-%d", round, w, i), e.entryBody("post", date, wallet, bank, 1))
			mu.Lock()
			switch {
			case a.status == 201:
				out.accepted++
			case a.problem == "limit-exceeded":
				out.refused++
				if a.body["account_id"] == nil {
					out.unnamed++
				}
			default:
				out.otherwise++
			}
			mu.Unlock()
			if a.status == 201 {
				e.expect("debit", a, "201")
				if time.Now().Before(giveUp) {
					continue
				}
				e.fail("worker %d still had debits accepted after a minute", w)
				return
			}
			e.expect("debit", a, "409 limit-exceeded")
			return
		}
	})
	return out
}

// Scenario 2: uniform. Random two-line entries between random pairs of 1,000
// accounts.
func TestUniform(t *testing.T) {
	e := newEnv(t, *workers)
	accounts := e.accounts("u", 1000)
	b := newBook()
	deadline := time.Now().Add(*duration)
	e.run(*workers, func(w int, r *rand.Rand) {
		for i := 0; time.Now().Before(deadline); i++ {
			from := r.IntN(len(accounts))
			to := (from + 1 + r.IntN(len(accounts)-1)) % len(accounts)
			amount := 1 + r.Int64N(500)
			a := e.send("POST", "/v1/entries", fmt.Sprintf("u-%d-%d", w, i), e.entryBody("post", date, accounts[from], accounts[to], amount))
			if e.expect("post", a, "201") {
				b.add(accounts[from], accounts[to], amount)
			}
		}
	})
	e.finish()
	e.checkBook(b, accounts, true)
}

// Scenario 3: opposed pairs. Half of the workers post A to B, the other half
// B to A: the classic deadlock shape.
func TestOpposedPairs(t *testing.T) {
	e := newEnv(t, *workers)
	b, accounts := opposedPairs(e)
	e.finish()
	e.checkBook(b, accounts, true)
}

func opposedPairs(e *env) (*book, []account) {
	ab := e.accounts("ab", 2)
	b := newBook()
	deadline := time.Now().Add(*duration)
	e.run(*workers, func(w int, r *rand.Rand) {
		from, to := ab[w%2], ab[1-w%2]
		for i := 0; time.Now().Before(deadline); i++ {
			amount := 1 + r.Int64N(100)
			if a := e.send("POST", "/v1/entries", fmt.Sprintf("ab-%d-%d", w, i), e.entryBody("post", date, from, to, amount)); e.expect("post", a, "201") {
				b.add(from, to, amount)
			}
		}
	})
	return b, ab
}

// Scenario 4: mixed two-phase. A quarter as many groups as workers; each
// group creates a pending entry, resolves it from two to four goroutines at
// once, and reverses a commit from two to four goroutines at once (Q3). So
// at most as many requests as workers run at a time.
func TestMixedTwoPhase(t *testing.T) {
	e := newEnv(t, *workers)
	limited, free := e.accounts("lim", 3, limitDebits), e.accounts("free", 7)
	all := slices.Concat(limited, free)
	b := newBook()
	for i, w := range limited {
		e.must("fund", e.send("POST", "/v1/entries", fmt.Sprint("fund-", i), e.entryBody("post", date, free[0], w, 1000)), "201")
		b.add(free[0], w, 1000)
	}

	var mu sync.Mutex
	var open []string // pending entries that no resolution won, for the last pass
	deadline := time.Now().Add(*duration)
	e.run(max(1, *workers/4), func(g int, r *rand.Rand) {
		for i := 0; time.Now().Before(deadline); i++ {
			key := fmt.Sprintf("g%d-%d", g, i)
			from := r.IntN(len(all))
			to := (from + 1 + r.IntN(len(all)-1)) % len(all)
			amount := 1 + r.Int64N(300)
			p := e.send("POST", "/v1/entries", key, e.entryBody("pending", date, all[from], all[to], amount))
			if !e.expect("pending", p, "201", "409 limit-exceeded") || p.status != 201 {
				continue
			}

			// Racing resolutions: exactly one wins.
			n := 2 + r.IntN(3)
			resolutions, commits := make([]answer, n), make([]bool, n)
			fns := make([]func(), n)
			for j := range n {
				commits[j] = r.IntN(2) == 0
				fns[j] = func() {
					if commits[j] {
						resolutions[j] = e.send("POST", "/v1/entries/"+p.id()+"/commit", fmt.Sprintf("%s-c%d", key, j), map[string]any{"effective_date": date})
					} else {
						resolutions[j] = e.send("POST", "/v1/entries/"+p.id()+"/void", fmt.Sprintf("%s-v%d", key, j), nil)
					}
				}
			}
			together(fns...)
			winner := -1
			for j, a := range resolutions {
				op := map[bool]string{true: "commit", false: "void"}[commits[j]]
				if a.status != 201 {
					e.expect(op, a, "409 already-resolved")
					continue
				}
				e.expect(op, a, "201")
				if winner >= 0 {
					e.fail("pending entry %s resolved twice: %s and %s", p.id(), resolutions[winner].id(), a.id())
				}
				winner = j
			}
			if winner < 0 {
				e.fail("pending entry %s: no resolution succeeded", p.id())
				mu.Lock()
				open = append(open, p.id())
				mu.Unlock()
				continue
			}
			if !commits[winner] {
				continue
			}
			b.add(all[from], all[to], amount)

			// Racing reversals of the commit: at most one wins.
			commit := resolutions[winner].id()
			reversals := make([]answer, 2+r.IntN(3))
			fns = fns[:0]
			for j := range reversals {
				fns = append(fns, func() {
					reversals[j] = e.send("POST", "/v1/entries/"+commit+"/reverse", fmt.Sprintf("%s-r%d", key, j), map[string]any{"effective_date": date})
				})
			}
			together(fns...)
			won := 0
			for _, a := range reversals {
				e.expect("reverse", a, "201", "409 already-reversed", "409 limit-exceeded")
				if a.status == 201 {
					won++
				}
			}
			switch won {
			case 0:
			case 1:
				b.add(all[to], all[from], amount)
			default:
				e.fail("commit %s reversed %d times", commit, won)
			}
		}
	})
	for i, id := range open {
		e.expect("last void", e.send("POST", "/v1/entries/"+id+"/void", fmt.Sprint("last-void-", i), nil), "201")
	}
	e.finish()
	e.checkBook(b, all, true)
}

// Scenario 5: same key storm. 100 keys, each sent by several workers at
// once, some with a changed body. The entries of the first 20 keys debit an
// empty limited wallet. Then the wallet is funded and every request is sent
// again, one at a time.
func TestSameKeyStorm(t *testing.T) {
	const keys, refusedKeys = 100, 20
	e := newEnv(t, *workers)
	wallet, bank, sales := e.accounts("wallet", 1, limitDebits)[0], e.accounts("bank", 1)[0], e.accounts("sales", 1)[0]

	// body is the request for key k in variant v. Variant 0 is the common
	// one; 1 and 2 change the amount, which changes the request.
	body := func(k, v int) map[string]any {
		if k < refusedKeys {
			return e.entryBody("post", date, wallet, sales, int64(5+v))
		}
		return e.entryBody("post", date, bank, sales, int64(10+v))
	}
	type request struct{ key, variant int }
	var requests []request
	r := rand.New(rand.NewPCG(seed(), 1<<32)) // #nosec G404 -- test data
	for k := range keys {
		for range 2 + r.IntN(4) {
			v := 0
			if r.IntN(3) == 0 {
				v = 1 + r.IntN(2)
			}
			// Copies of one key are next to each other, so different workers
			// take them at about the same moment.
			requests = append(requests, request{k, v})
		}
	}
	send := func(q request) answer {
		return e.send("POST", "/v1/entries", fmt.Sprint("storm-", q.key), body(q.key, q.variant))
	}

	storm := make([]answer, len(requests))
	var next atomic.Int64
	e.run(*workers, func(int, *rand.Rand) {
		for {
			i := int(next.Add(1) - 1)
			if i >= len(requests) {
				return
			}
			allowed := []string{"201", "409 idempotency-key-in-progress", "409 idempotency-key-reused"}
			if requests[i].key < refusedKeys {
				allowed = append(allowed, "409 limit-exceeded")
			}
			storm[i] = send(requests[i])
			e.expect("storm", storm[i], allowed...)
		}
	})

	e.must("fund", e.send("POST", "/v1/entries", "fund-wallet", e.entryBody("post", date, bank, wallet, 1000)), "201")
	final := make([]answer, len(requests))
	for i, q := range requests {
		final[i] = send(q)
		e.expect("again", final[i], "201", "409 limit-exceeded", "409 idempotency-key-reused")
	}

	for k := range keys {
		want := "201"
		if k < refusedKeys {
			want = "409 limit-exceeded" // the first decided answer, though the wallet could now pay (ADR-0003 B)
		}
		winner, first := -1, answer{}
		for i, q := range requests {
			if q.key != k || final[i].problem == "idempotency-key-reused" {
				continue
			}
			a := final[i]
			switch {
			case winner >= 0 && q.variant != winner:
				e.fail("key %d: variants %d and %d both got %s", k, winner, q.variant, a)
			case !a.replayed:
				e.fail("key %d: %s again without Idempotent-Replayed", k, a)
			case a.String() != want:
				e.fail("key %d: %s again, want %s", k, a, want)
			case winner >= 0 && a.id() != first.id():
				e.fail("key %d: replayed entry %s, earlier %s", k, a.id(), first.id())
			}
			if winner < 0 {
				winner, first = q.variant, a
			}
		}
		if winner < 0 {
			e.fail("key %d: every request was refused as reused; none is the first", k)
			continue
		}
		// What the storm decided must be what the last round replays.
		for i, q := range requests {
			a := storm[i]
			if q.key != k || (a.status != 201 && a.problem != "limit-exceeded") {
				continue
			}
			if q.variant != winner || a.String() != first.String() || a.id() != first.id() {
				e.fail("key %d: the storm answered variant %d with %s %s; the replay is variant %d with %s %s",
					k, q.variant, a, a.id(), winner, first, first.id())
			}
		}
	}
	e.finish()
}

// Scenario 6: post versus close. One worker closes the ledger a day at a
// time, about ten times a second; the others post, reserve, commit, void and
// reverse their own entries, dated around the watermark. An entry request
// sent after a close was answered, and dated in that closed period, must not
// succeed; a void is exempt (invariant 7).
func TestPostVersusClose(t *testing.T) {
	e := newEnv(t, *workers)
	bank, sales := e.accounts("bank", 1)[0], e.accounts("sales", 1)[0]
	b := newBook()

	// Far enough in the past that the closes never reach today.
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	base := time.Now().In(kolkata).AddDate(0, 0, -4000)
	day := func(n int64) string { return base.AddDate(0, 0, int(n)).Format(time.DateOnly) }
	e.must("first close", e.send("POST", "/v1/ledgers/"+e.ledger+"/close", "close-0", map[string]any{"closed_through": day(0)}), "201")

	var closedThrough, accepted, refused atomic.Int64 // days after base; answers to dated requests
	// A close waits for every posting in flight, so it takes longer than the
	// tenth of a second the closer aims for. The scenario therefore runs
	// past the duration until 20 closes are done, but at most a minute.
	const minCloses = 20
	deadline, giveUp := time.Now().Add(*duration), time.Now().Add(time.Minute)
	var closing atomic.Bool
	closing.Store(true)

	// dated sends a request with a date and checks it against the watermark
	// that was answered before it was sent.
	dated := func(op string, d, known int64, send func() answer) answer {
		a := send()
		if !e.expect(op, a, "201", "409 period-closed") {
			return a
		}
		if a.status != 201 {
			refused.Add(1)
			return a
		}
		accepted.Add(1)
		if d <= known {
			e.fail("%s dated %s got 201 after the close through %s was answered", op, day(d), day(known))
		}
		return a
	}

	e.run(*workers, func(w int, r *rand.Rand) {
		if w == 0 {
			defer closing.Store(false)
			for n := int64(1); (time.Now().Before(deadline) || n <= minCloses) && time.Now().Before(giveUp); n++ {
				next := time.Now().Add(100 * time.Millisecond)
				a := e.send("POST", "/v1/ledgers/"+e.ledger+"/close", fmt.Sprint("close-", n), map[string]any{"closed_through": day(n)})
				if !e.expect("close", a, "201") {
					return
				}
				closedThrough.Store(n)
				time.Sleep(time.Until(next))
			}
			return
		}
		type entry struct {
			id       string
			from, to account
			amount   int64
		}
		var open, reversible []entry
		for i := 0; closing.Load(); i++ {
			key := fmt.Sprintf("w%d-%d", w, i)
			known := closedThrough.Load()
			d := known - 2 + r.Int64N(6)
			from, to := bank, sales
			if r.IntN(2) == 0 {
				from, to = sales, bank
			}
			amount := 1 + r.Int64N(100)
			switch op := r.IntN(5); {
			case op == 3 && len(open) > 0:
				j := r.IntN(len(open))
				p := open[j]
				if r.IntN(3) == 0 {
					e.expect("void", e.send("POST", "/v1/entries/"+p.id+"/void", key, nil), "201")
					open = slices.Delete(open, j, j+1)
					continue
				}
				a := dated("commit", d, known, func() answer {
					return e.send("POST", "/v1/entries/"+p.id+"/commit", key, map[string]any{"effective_date": day(d)})
				})
				if a.status == 201 {
					b.add(p.from, p.to, p.amount)
					open = slices.Delete(open, j, j+1)
					reversible = append(reversible, entry{a.id(), p.from, p.to, p.amount})
				}
			case op == 4 && len(reversible) > 0:
				j := r.IntN(len(reversible))
				x := reversible[j]
				a := dated("reverse", d, known, func() answer {
					return e.send("POST", "/v1/entries/"+x.id+"/reverse", key, map[string]any{"effective_date": day(d)})
				})
				if a.status == 201 {
					b.add(x.to, x.from, x.amount)
					reversible = slices.Delete(reversible, j, j+1)
				}
			default:
				mode := "post"
				if op == 2 {
					mode = "pending"
				}
				a := dated(mode, d, known, func() answer {
					return e.send("POST", "/v1/entries", key, e.entryBody(mode, day(d), from, to, amount))
				})
				switch {
				case a.status != 201:
				case mode == "post":
					b.add(from, to, amount)
					reversible = append(reversible, entry{a.id(), from, to, amount})
				default:
					open = append(open, entry{a.id(), from, to, amount})
				}
			}
		}
	})
	e.finish()
	e.checkBook(b, []account{bank, sales}, false)
	if n := closedThrough.Load(); n < minCloses {
		t.Errorf("only %d closes: the run proves nothing", n)
	}
	if accepted.Load() == 0 || refused.Load() == 0 {
		t.Errorf("%d dated requests accepted and %d refused as period-closed; both must happen or the run proves nothing",
			accepted.Load(), refused.Load())
	}
}
