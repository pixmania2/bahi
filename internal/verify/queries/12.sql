-- 12. Events. Every entry and every close commits together with exactly one outbox event, and no event exists without its entry or close. A published event may be deleted after 7 days.
-- Nothing deletes events until the relay of milestone M2, so for now every event must be there.
WITH entry_events AS (
    SELECT tenant_id, subject, type FROM outbox WHERE type LIKE 'ledger.entry.%'
), close_events AS (
    SELECT tenant_id, subject, payload -> 'data' ->> 'closed_through' AS closed_through
      FROM outbox
     WHERE type = 'ledger.period.closed.v1'
)
SELECT e.tenant_id, 'entry ' || e.id AS subject,
       CASE WHEN o.n IS NULL THEN 'has no event'
            ELSE format('%s has %s event(s): %s', e.kind, o.n, o.types) END AS detail
  FROM entries e
  LEFT JOIN (SELECT tenant_id, subject, count(*) AS n, string_agg(type, ', ' ORDER BY type) AS types
               FROM entry_events
              GROUP BY tenant_id, subject) o ON o.tenant_id = e.tenant_id AND o.subject = e.id::text
 WHERE o.types IS DISTINCT FROM CASE e.kind WHEN 'pending' THEN 'ledger.entry.pending.v1'
                                            WHEN 'void'    THEN 'ledger.entry.voided.v1'
                                            ELSE 'ledger.entry.posted.v1' END
UNION ALL
SELECT c.tenant_id, 'ledger ' || c.ledger_id,
       format('close through %s has %s event(s)', c.closed_through, count(o.subject))
  FROM period_closes c
  LEFT JOIN close_events o ON o.tenant_id = c.tenant_id AND o.subject = c.ledger_id::text
                          AND o.closed_through = to_char(c.closed_through, 'YYYY-MM-DD')
 GROUP BY c.tenant_id, c.ledger_id, c.closed_through
HAVING count(o.subject) <> 1
UNION ALL
SELECT o.tenant_id, 'entry ' || o.subject, format('does not exist, but has an event %s', o.type)
  FROM entry_events o
  LEFT JOIN entries e ON e.tenant_id = o.tenant_id AND e.id::text = o.subject
 WHERE e.id IS NULL
UNION ALL
SELECT o.tenant_id, 'ledger ' || o.subject, format('has an event for a close through %s that does not exist', o.closed_through)
  FROM close_events o
  LEFT JOIN period_closes c ON c.tenant_id = o.tenant_id AND c.ledger_id::text = o.subject
                           AND to_char(c.closed_through, 'YYYY-MM-DD') = o.closed_through
 WHERE c.ledger_id IS NULL
UNION ALL
SELECT tenant_id, 'event ' || event_id, format('has the unknown type %s', type)
  FROM outbox
 WHERE type NOT LIKE 'ledger.entry.%' AND type <> 'ledger.period.closed.v1'
