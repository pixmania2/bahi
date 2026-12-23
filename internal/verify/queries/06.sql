-- 6. Idempotency. For entry and close requests, within a tenant and while the key is kept (7 days), a key creates at most one entry or close. The same key with the same request returns the first decided answer, whether success or a 409/422 business refusal. The same key with a different request is refused.
-- The data shows only part of this. That a retry gets the same answer is proved by the tests.
SELECT k.tenant_id, 'idempotency key ' || quote_literal(k.key) AS subject,
       format('names entry %s, which does not exist', k.entry_id) AS detail
  FROM idempotency_keys k
  LEFT JOIN entries e ON e.id = k.entry_id AND e.tenant_id = k.tenant_id
 WHERE k.entry_id IS NOT NULL AND e.id IS NULL
UNION ALL
SELECT k.tenant_id, 'entry ' || k.entry_id,
       format('created under %s keys: %s', count(*), string_agg(quote_literal(k.key), ', ' ORDER BY k.key))
  FROM idempotency_keys k
 WHERE k.entry_id IS NOT NULL
 GROUP BY k.tenant_id, k.entry_id
HAVING count(*) > 1
