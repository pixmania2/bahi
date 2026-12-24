-- PurgeKeysPage looks at the next @page_size idempotency keys after
-- (@after_tenant, @after_key), of every tenant, and deletes those whose last
-- claim is older than the retention. It returns the last key it looked at and
-- how many it deleted, or no row at the end of the table. Only bahi_maint may
-- run it.
--
-- The age counts from the last claim, not from created_at: a key that was
-- released keeps its created_at when a later request claims it, and that
-- request is promised the full retention. The last claim is lease_until
-- (which is the claim plus the lease, so a key lives a little longer, never
-- shorter). It is -infinity on a released key; then created_at counts.
--
-- The age must be tested in the DELETE itself, not while selecting the page.
-- If a request claims the key at the same moment, the DELETE waits for it and
-- then tests its own WHERE again, on the new row. It would not run the page
-- query again.
--
-- name: PurgeKeysPage :one
WITH page AS MATERIALIZED (
    SELECT p.tenant_id, p.key
    FROM idempotency_keys p
    WHERE (p.tenant_id, p.key) > (@after_tenant::uuid, @after_key::text)
    ORDER BY p.tenant_id, p.key
    LIMIT @page_size
), purged AS (
    DELETE FROM idempotency_keys k
    USING page
    WHERE k.tenant_id = page.tenant_id AND k.key = page.key
      AND greatest(k.created_at, k.lease_until) < now() - make_interval(secs => @retention_seconds::float8)
    RETURNING k.key
)
SELECT page.tenant_id, page.key, (SELECT count(*) FROM purged) AS purged
FROM page
ORDER BY page.tenant_id DESC, page.key DESC
LIMIT 1;
