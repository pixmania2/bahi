-- 8. Immutable journal. A committed entry and its lines are never changed or deleted.
-- This half compares the line columns that the content hash does not cover with their entry. The other half recomputes the hashes in Go (hash.go). A deleted entry leaves its event behind, which check 12 reports.
SELECT e.tenant_id, 'entry ' || e.id AS subject,
       format('line %s has book %s and date %s, but the entry is a %s dated %s',
              l.line_no, l.book, l.effective_date, e.kind, e.effective_date) AS detail
  FROM entry_lines l
  JOIN entries e ON e.id = l.entry_id
 WHERE l.book <> CASE e.kind WHEN 'pending' THEN 'N' ELSE 'P' END
    OR l.effective_date <> e.effective_date
