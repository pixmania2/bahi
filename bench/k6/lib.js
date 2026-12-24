// Shared by the two workloads. bench/run starts k6 and sets every variable
// that is read here; see docs/benchmarks/README.md.
import http from 'k6/http';
import exec from 'k6/execution';
import { SharedArray } from 'k6/data';
import { Counter, Gauge, Trend } from 'k6/metrics';

const warmup = Number(__ENV.BENCH_WARMUP_MS);
const measured = Number(__ENV.BENCH_DURATION_MS);
const seeded = JSON.parse(open(__ENV.BENCH_ACCOUNTS)); // { ledger, hot, accounts: [...] }
// One copy for all virtual users instead of one each.
const accounts = new SharedArray('accounts', () => JSON.parse(open(__ENV.BENCH_ACCOUNTS)).accounts);
const { ledger, hot } = seeded;

// Only requests that start inside the measured window count, except for
// `unexpected`, which must be zero in the warm-up too.
const latency = new Trend('entry_latency', true); // every answer, 503 included
const entries = new Counter('entries'); // 201
const gaveUp = new Counter('gave_up'); // 503 retry-exhausted
const unexpected = new Counter('unexpected'); // anything else, or no answer
const windowStart = new Gauge('window_start_ms'); // so that bench/run can cut its own samples to the window

// Closed loop: each user sends the next request when it has its answer, so
// the load adapts to the service. Open loop: requests start at a fixed rate
// whatever the service does, so a slow answer does not hide the queue behind
// it. The users are only there to carry the requests that are under way.
const scenario = __ENV.BENCH_MODE === 'open'
  ? {
    executor: 'constant-arrival-rate',
    rate: Number(__ENV.BENCH_RATE),
    timeUnit: '1s',
    preAllocatedVUs: Number(__ENV.BENCH_VUS),
    maxVUs: Number(__ENV.BENCH_VUS),
  }
  : { executor: 'constant-vus', vus: Number(__ENV.BENCH_VUS) };

export const options = {
  scenarios: { load: { ...scenario, duration: `${warmup + measured}ms`, gracefulStop: '30s' } },
  // Latency and 503s are reported, not judged. An unexpected answer means
  // that the run measures something else, so it ends at once.
  thresholds: { unexpected: [{ threshold: 'count<1', abortOnFail: true }] },
  summaryTrendStats: ['avg', 'med', 'p(99)', 'p(99.9)', 'max', 'count'],
  discardResponseBodies: true,
};

export function randomAccount() {
  return accounts[Math.floor(Math.random() * accounts.length)];
}

export function hotAccount() {
  return hot;
}

// post sends one entry with two lines.
export function post(debit, credit) {
  const amount = String(1 + Math.floor(Math.random() * 10000)); // minor units
  const body = JSON.stringify({
    ledger_id: ledger,
    mode: 'post',
    effective_date: __ENV.BENCH_DATE,
    lines: [
      { account_id: debit, direction: 'debit', amount_minor: amount },
      { account_id: credit, direction: 'credit', amount_minor: amount },
    ],
  });
  if (__ITER === 0) windowStart.add(exec.scenario.startTime + warmup);
  const age = Date.now() - exec.scenario.startTime - warmup;
  const res = http.post(`${__ENV.BENCH_URL}/v1/entries`, body, {
    headers: {
      Authorization: `Bearer ${__ENV.BENCH_KEY}`,
      'Content-Type': 'application/json',
      // Each run has its own database, so user and iteration are unique.
      'Idempotency-Key': `load-${__VU}-${__ITER}`,
    },
    timeout: '30s',
  });
  if (res.status !== 201 && res.status !== 503) {
    unexpected.add(1);
    console.error(`status ${res.status} ${res.error}`);
    return;
  }
  if (age < 0 || age >= measured) return;
  latency.add(res.timings.duration);
  (res.status === 201 ? entries : gaveUp).add(1);
}

export function handleSummary(data) {
  return { [__ENV.BENCH_SUMMARY]: JSON.stringify(data.metrics) };
}
