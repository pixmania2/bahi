-- 14. One reversal. A post or commit entry is reversed at most once, by an entry with the same lines and every direction flipped. A reversal cannot itself be reversed.
SELECT r.tenant_id, 'entry ' || r.reverses_entry_id AS subject,
       format('reversed %s times: %s', count(*), string_agg(r.id::text, ', ' ORDER BY r.id)) AS detail
  FROM entries r
 WHERE r.reverses_entry_id IS NOT NULL
 GROUP BY r.tenant_id, r.reverses_entry_id
HAVING count(*) > 1
UNION ALL
SELECT r.tenant_id, 'entry ' || r.id,
       CASE WHEN o.id IS NULL THEN format('reverses entry %s, which does not exist', r.reverses_entry_id)
            WHEN o.kind NOT IN ('post', 'commit') THEN format('reverses entry %s, which is a %s', o.id, o.kind)
            WHEN o.reverses_entry_id IS NOT NULL THEN format('reverses entry %s, which is itself a reversal', o.id)
            ELSE format('reverses entry %s of ledger %s', o.id, o.ledger_id) END
  FROM entries r
  LEFT JOIN entries o ON o.id = r.reverses_entry_id AND o.tenant_id = r.tenant_id
 WHERE r.reverses_entry_id IS NOT NULL
   AND (o.id IS NULL OR o.kind NOT IN ('post', 'commit') OR o.reverses_entry_id IS NOT NULL OR o.ledger_id <> r.ledger_id)
UNION ALL
-- A FULL JOIN also finds a line that only one of the two entries has.
SELECT r.tenant_id, 'entry ' || r.id, format('lines are not those of entry %s with directions flipped', r.reverses_entry_id)
  FROM entries r
 WHERE r.id IN (
    SELECT coalesce(x.reversal_id, y.reversal_id)
      FROM (SELECT e.id AS reversal_id, l.line_no, l.account_id, l.asset_code, l.direction, l.amount_minor
              FROM entries e JOIN entry_lines l ON l.entry_id = e.id
             WHERE e.reverses_entry_id IS NOT NULL) x
      FULL JOIN
           (SELECT e.id AS reversal_id, l.line_no, l.account_id, l.asset_code,
                   CASE l.direction WHEN 'D' THEN 'C' ELSE 'D' END AS direction, l.amount_minor
              FROM entries e JOIN entry_lines l ON l.entry_id = e.reverses_entry_id) y
        ON y.reversal_id = x.reversal_id AND y.line_no = x.line_no
     WHERE (x.account_id, x.asset_code, x.direction, x.amount_minor)
           IS DISTINCT FROM (y.account_id, y.asset_code, y.direction, y.amount_minor))
