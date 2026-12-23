-- 3. No drift. An account's posted totals equal the sum of its lines in post and commit entries. Its pending totals equal the sum of its lines in pending entries that are not yet committed or voided.
-- The kind of the entry decides which total a line belongs to, not the line's book column, which check 8 covers.
WITH moved AS (
    SELECT l.account_id, l.direction, l.amount_minor, e.kind = 'pending' AS pending
      FROM entry_lines l
      JOIN entries e ON e.id = l.entry_id
     WHERE e.kind IN ('post', 'commit')
        OR e.kind = 'pending' AND NOT EXISTS (SELECT 1 FROM entries r WHERE r.resolves_entry_id = e.id)
), sums AS (
    SELECT account_id,
           coalesce(sum(amount_minor) FILTER (WHERE direction = 'D' AND NOT pending), 0) AS debits_posted,
           coalesce(sum(amount_minor) FILTER (WHERE direction = 'C' AND NOT pending), 0) AS credits_posted,
           coalesce(sum(amount_minor) FILTER (WHERE direction = 'D' AND pending), 0)     AS debits_pending,
           coalesce(sum(amount_minor) FILTER (WHERE direction = 'C' AND pending), 0)     AS credits_pending
      FROM moved
     GROUP BY account_id
), expected AS (
    SELECT a.tenant_id, a.id,
           coalesce(s.debits_posted, 0)  AS debits_posted,  coalesce(s.credits_posted, 0)  AS credits_posted,
           coalesce(s.debits_pending, 0) AS debits_pending, coalesce(s.credits_pending, 0) AS credits_pending
      FROM accounts a
      LEFT JOIN sums s ON s.account_id = a.id
)
SELECT x.tenant_id, 'account ' || x.id AS subject,
       CASE WHEN b.account_id IS NULL THEN 'has no balance row'
            ELSE format('totals are posted D %s C %s, pending D %s C %s; the lines give posted D %s C %s, pending D %s C %s',
                        b.debits_posted, b.credits_posted, b.debits_pending, b.credits_pending,
                        x.debits_posted, x.credits_posted, x.debits_pending, x.credits_pending) END AS detail
  FROM expected x
  LEFT JOIN account_balances b ON b.account_id = x.id
 WHERE b.account_id IS NULL
    OR (b.debits_posted, b.credits_posted, b.debits_pending, b.credits_pending)
       <> (x.debits_posted, x.credits_posted, x.debits_pending, x.credits_pending)
