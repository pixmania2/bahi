-- 4. Limits. On an account whose debits are limited, posted plus pending debits never exceed posted credits. The mirror rule holds for limited credits. This applies to current totals, not to balances as of a past date.
-- Read from accounts.flags (1 = debits limited, 2 = credits limited). The database enforces the limit through a copy on the balance row, so a copy that differs is reported too.
-- The totals are cast to numeric, because adding two large bigints could overflow.
SELECT a.tenant_id, 'account ' || a.id AS subject,
       format('debits limited: posted %s + pending %s exceed credits %s', b.debits_posted, b.debits_pending, b.credits_posted) AS detail
  FROM accounts a
  JOIN account_balances b ON b.account_id = a.id
 WHERE a.flags & 1 <> 0 AND b.debits_posted::numeric + b.debits_pending > b.credits_posted
UNION ALL
SELECT a.tenant_id, 'account ' || a.id,
       format('credits limited: posted %s + pending %s exceed debits %s', b.credits_posted, b.credits_pending, b.debits_posted)
  FROM accounts a
  JOIN account_balances b ON b.account_id = a.id
 WHERE a.flags & 2 <> 0 AND b.credits_posted::numeric + b.credits_pending > b.debits_posted
UNION ALL
SELECT a.tenant_id, 'account ' || a.id,
       format('flags are %s, but the balance row has limit_debits %s, limit_credits %s', a.flags, b.limit_debits, b.limit_credits)
  FROM accounts a
  JOIN account_balances b ON b.account_id = a.id
 WHERE b.limit_debits <> (a.flags & 1 <> 0) OR b.limit_credits <> (a.flags & 2 <> 0)
