# ADR-0003: Idempotency semantics

- **Status:** Proposed
- **Date:** 2026-11-16
- **Project:** P1 Bahi
- **Deciders:** Hardik Agrawal

## Context

Clients retry: on timeouts, on 5xx, after their own crashes. A retried mutation must not create a second
entry (invariant 6). The stack-wide convention is an `Idempotency-Key` header on every mutating request,
kept at least 24 hours, with `409` for the same key on a different body. This ADR settles what that means
exactly: where the key is stored, what counts as "the same request", what is replayed, and what happens
when two copies arrive at once.

## Options considered

| Option | Pros | Cons | Evidence (measurement / reference) |
|--------|------|------|-----------------------------------|
| **A. Key row in the mutation's transaction; only committed mutations are remembered** | Atomic by construction: key and entry commit or vanish together; no in-progress state, no recovery job, no stuck keys; concurrent duplicates serialise on the primary key | A failed attempt leaves no trace, so "same key, same response" holds only for successes; a retry after a state-dependent failure (limit exceeded) may succeed | To test: §8.2 and §8.3 of the design doc under each concurrency strategy |
| **B. Two-step key.** Transaction 1 inserts the key as in-progress and commits; transaction 2 does the work and stores the outcome, success or failure | Strict "same key, same response" including errors; a concurrent duplicate can be answered immediately with "in progress" instead of waiting | A crash between the steps leaves an in-progress key that needs a timeout and a takeover rule; three states to test; two commits per request; the takeover rule is where double execution creeps back in | Stripe's API documentation describes this behaviour: the first result is saved once execution begins, including `500` responses, while validation failures and concurrent conflicts are not saved |
| **C. Natural key only.** Rely on the unique external reference `(ledger, system, id)` | No extra table | Not every mutation has one (close, commit, void, account creation); cannot replay a response; cannot tell a retry from a genuine duplicate | Kept as a second line of defence, not as the mechanism |
| **D. Client-supplied entry id is the key** | One identifier; maps directly to engines that work this way | Changes the API shape for every producer; only covers entry creation; clients must generate well-formed ids | Relevant again in ADR-0006 |

Sub-decisions (independent of A vs B):

| Topic | Options | Proposal |
|-------|---------|----------|
| Scope | Per tenant; per tenant and route | Per tenant. The route is part of the request hash, so a key reused on another route is a mismatch |
| Key format | UUID only; opaque string | Opaque string, 1 to 255 visible ASCII characters; recommend UUIDs to clients |
| "Same request" | Raw body bytes; canonical form of the validated request | Canonical form (method, path, validated request re-serialised deterministically), SHA-256 |
| Mismatch status | `409`; `422` | `409`, matching the stack convention |
| What is replayed | Stored status and body; a fresh read of the resource | Stored status and body, plus `Idempotent-Replayed: true` |
| Retention | 24 hours; 7 days; forever | 7 days, purged by a maintenance role. After purge the external reference still protects producers that send one |
| Missing header on a mutation | Reject; generate one | Reject with `400` |
| Concurrent same key | Wait; fail fast | Wait (falls out of option A: the second insert blocks on the unique index) |

Note for the serializable strategy (ADR-0001): a duplicate that arrives while the first is still running
is expected to surface as a serialization failure rather than a clean "zero rows inserted", and to resolve
on the automatic retry. The concurrent same-key test must run under every strategy to confirm it.

## Recommendation (reviewer)

**A**, plus the unique external reference from C. It is the option that cannot leave the system in a state
that needs repair, and it is small enough to explain line by line.

The cost must be stated wherever the guarantee is stated: invariant 6 becomes "a key never yields two
entries, and a replay of a *succeeded* request returns the original response". A producer that needs
failed outcomes to be sticky is the trigger to revisit B.

## Decision

_To be written by the owner._

## Consequences

- Positive: _owner_
- Negative / accepted risks: _owner_
- Follow-ups if A is chosen: reword invariant 6; purge job and role; replay counter metric; contract text
  for `Idempotent-Replayed`.

## How we'll know we were wrong

Proposed signals:

- A producer double-acts because a retried request succeeded after its first attempt had failed.
- False `409` mismatches from clients that re-serialise bodies (the canonical form is wrong).
- The key table becomes a measurable share of write cost or storage at benchmark rates.
