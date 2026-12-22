-- Reads for the balance and statement endpoints (W3-02). Each one says
-- book = 'P' literally, because that is what lets PostgreSQL use the partial
-- index entry_lines_statement. Pending lines are not in that index at all.

-- PostedTotalsThrough adds up an account's posted lines up to and including
-- the date `through`. sum(bigint) is numeric, so only the cast back can
-- overflow, and that is an error (22003), never a wrong number.
--
-- name: PostedTotalsThrough :one
SELECT coalesce(sum(amount_minor) FILTER (WHERE direction = 'D'), 0)::bigint AS debits,
       coalesce(sum(amount_minor) FILTER (WHERE direction = 'C'), 0)::bigint AS credits
FROM entry_lines
WHERE account_id = @account_id AND book = 'P' AND effective_date <= @through;

-- PostedTotalsBefore is PostedTotalsThrough without the day itself: the
-- opening balance of a statement that starts on `before`.
--
-- name: PostedTotalsBefore :one
SELECT coalesce(sum(amount_minor) FILTER (WHERE direction = 'D'), 0)::bigint AS debits,
       coalesce(sum(amount_minor) FILTER (WHERE direction = 'C'), 0)::bigint AS credits
FROM entry_lines
WHERE account_id = @account_id AND book = 'P' AND effective_date < @before;

-- StatementLines returns the posted lines that follow the position
-- (after_date, after_entry, after_line) in statement order (ADR-0009), up to
-- and including the date `through`. Comparing the three columns as one row
-- lets the index start reading exactly there, however far into the statement
-- that is. The position does not have to be an existing line.
--
-- name: StatementLines :many
SELECT l.effective_date, l.entry_id, l.line_no, l.direction, l.amount_minor, e.description
FROM entry_lines AS l
JOIN entries AS e ON e.id = l.entry_id
WHERE l.account_id = @account_id AND l.book = 'P'
  AND (l.effective_date, l.entry_id, l.line_no) > (@after_date::date, @after_entry::uuid, @after_line::integer)
  AND l.effective_date <= @through
ORDER BY l.effective_date, l.entry_id, l.line_no
LIMIT @max_lines;
