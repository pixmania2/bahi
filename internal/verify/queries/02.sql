-- 2. Balanced ledger. In each ledger, for each asset, posted debits over all accounts equal posted credits. The same holds for pending totals.
SELECT a.tenant_id, 'ledger ' || a.ledger_id AS subject,
       format('asset %s: posted debits %s, credits %s; pending debits %s, credits %s', a.asset_code,
              sum(b.debits_posted), sum(b.credits_posted), sum(b.debits_pending), sum(b.credits_pending)) AS detail
  FROM accounts a
  JOIN account_balances b ON b.account_id = a.id
 GROUP BY a.tenant_id, a.ledger_id, a.asset_code
HAVING sum(b.debits_posted) <> sum(b.credits_posted) OR sum(b.debits_pending) <> sum(b.credits_pending)
