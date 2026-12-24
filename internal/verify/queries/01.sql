-- 1. Balanced entries. In every post, pending and commit entry, debits equal credits for each asset, and are greater than zero. Every line uses an account of the entry's own ledger. A void has no lines.
SELECT e.tenant_id, 'entry ' || e.id AS subject,
       format('asset %s: debits %s, credits %s', l.asset_code, l.debits, l.credits) AS detail
  FROM entries e
  JOIN (SELECT entry_id, asset_code,
               coalesce(sum(amount_minor) FILTER (WHERE direction = 'D'), 0) AS debits,
               coalesce(sum(amount_minor) FILTER (WHERE direction = 'C'), 0) AS credits
          FROM entry_lines
         GROUP BY entry_id, asset_code) l ON l.entry_id = e.id
 WHERE e.kind <> 'void' AND (l.debits <> l.credits OR l.debits <= 0)
UNION ALL
SELECT e.tenant_id, 'entry ' || e.id, format('%s with %s line(s)', e.kind, count(l.entry_id))
  FROM entries e
  LEFT JOIN entry_lines l ON l.entry_id = e.id
 GROUP BY e.tenant_id, e.id, e.kind
HAVING CASE e.kind WHEN 'void' THEN count(l.entry_id) > 0 ELSE count(l.entry_id) < 2 END
UNION ALL
SELECT e.tenant_id, 'entry ' || e.id,
       CASE WHEN a.id IS NULL THEN format('line %s: account %s does not exist', l.line_no, l.account_id)
            WHEN a.ledger_id <> e.ledger_id THEN format('line %s: account %s is in ledger %s', l.line_no, a.id, a.ledger_id)
            ELSE format('line %s: asset %s, but account %s holds %s', l.line_no, l.asset_code, a.id, a.asset_code) END
  FROM entries e
  JOIN entry_lines l ON l.entry_id = e.id
  LEFT JOIN accounts a ON a.id = l.account_id AND a.tenant_id = e.tenant_id
 WHERE a.id IS NULL OR a.ledger_id <> e.ledger_id OR a.asset_code <> l.asset_code
