-- 5. One resolution. A pending entry is committed or voided at most once, never both. A commit has exactly the pending entry's lines, and a void has its date.
SELECT r.tenant_id, 'entry ' || r.resolves_entry_id AS subject,
       format('resolved %s times: %s', count(*), string_agg(r.kind || ' ' || r.id, ', ' ORDER BY r.id)) AS detail
  FROM entries r
 WHERE r.resolves_entry_id IS NOT NULL
 GROUP BY r.tenant_id, r.resolves_entry_id
HAVING count(*) > 1
UNION ALL
SELECT r.tenant_id, 'entry ' || r.id,
       CASE WHEN p.id IS NULL THEN format('resolves entry %s, which does not exist', r.resolves_entry_id)
            WHEN p.kind <> 'pending' THEN format('resolves entry %s, which is a %s', p.id, p.kind)
            WHEN p.ledger_id <> r.ledger_id THEN format('resolves entry %s of ledger %s', p.id, p.ledger_id)
            ELSE format('void dated %s, but entry %s is dated %s', r.effective_date, p.id, p.effective_date) END
  FROM entries r
  LEFT JOIN entries p ON p.id = r.resolves_entry_id AND p.tenant_id = r.tenant_id
 WHERE r.resolves_entry_id IS NOT NULL
   AND (p.id IS NULL OR p.kind <> 'pending' OR p.ledger_id <> r.ledger_id
        OR r.kind = 'void' AND r.effective_date <> p.effective_date)
UNION ALL
-- A FULL JOIN also finds a line that only one of the two entries has.
SELECT c.tenant_id, 'entry ' || c.id, format('lines differ from those of pending entry %s', c.resolves_entry_id)
  FROM entries c
 WHERE c.id IN (
    SELECT coalesce(x.commit_id, y.commit_id)
      FROM (SELECT e.id AS commit_id, l.line_no, l.account_id, l.asset_code, l.direction, l.amount_minor
              FROM entries e JOIN entry_lines l ON l.entry_id = e.id
             WHERE e.kind = 'commit') x
      FULL JOIN
           (SELECT e.id AS commit_id, l.line_no, l.account_id, l.asset_code, l.direction, l.amount_minor
              FROM entries e JOIN entry_lines l ON l.entry_id = e.resolves_entry_id
             WHERE e.kind = 'commit') y
        ON y.commit_id = x.commit_id AND y.line_no = x.line_no
     WHERE (x.account_id, x.asset_code, x.direction, x.amount_minor)
           IS DISTINCT FROM (y.account_id, y.asset_code, y.direction, y.amount_minor))
