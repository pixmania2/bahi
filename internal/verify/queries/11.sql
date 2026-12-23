-- 11. Totals. No account total is ever negative, and posted totals never decrease.
-- Only the first half can be seen in the data.
SELECT tenant_id, 'account ' || account_id AS subject,
       format('posted D %s C %s, pending D %s C %s', debits_posted, credits_posted, debits_pending, credits_pending) AS detail
  FROM account_balances
 WHERE least(debits_posted, credits_posted, debits_pending, credits_pending) < 0
