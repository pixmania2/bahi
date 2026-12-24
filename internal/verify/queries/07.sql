-- 7. Closed periods. No post, pending, commit or reversal has an effective date on or before the close watermark in force when it committed. A void is exempt, because it keeps its pending entry's date and changes no posted figure.
-- Necessary, not sufficient: it finds entries written after a close, but the racing tests of W4-02 are the proof.
SELECT e.tenant_id, 'entry ' || e.id AS subject,
       format('%s dated %s was created at %s, but the ledger was already closed through %s',
              e.kind, e.effective_date, e.created_at, max(c.closed_through)) AS detail
  FROM entries e
  JOIN period_closes c ON c.ledger_id = e.ledger_id
                      AND c.closed_through >= e.effective_date
                      AND c.closed_at < e.created_at
 WHERE e.kind <> 'void'
 GROUP BY e.tenant_id, e.id, e.kind, e.effective_date, e.created_at
