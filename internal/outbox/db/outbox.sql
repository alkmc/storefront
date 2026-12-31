-- name: InsertOutbox :exec
INSERT INTO outbox (message_id, event_type, payload)
VALUES (@message_id, @event_type, @payload);

-- name: NotifyOutbox :exec
SELECT pg_notify(@channel::text, '');

-- name: ClaimOutbox :many
SELECT id, message_id, event_type, payload, attempts, created_at
FROM outbox
WHERE next_attempt_at <= now()
ORDER BY id
LIMIT $1
FOR UPDATE SKIP LOCKED;

-- name: DeleteOutbox :exec
DELETE FROM outbox
WHERE id = ANY(@ids::bigint[]);

-- name: BumpOutbox :exec
UPDATE outbox
SET attempts = attempts + 1,
    next_attempt_at = now() + make_interval(secs => LEAST(POWER(2, attempts), 30))
WHERE id = ANY(@ids::bigint[]);

-- name: InsertDeadOutbox :exec
INSERT INTO outbox_dead (id, message_id, event_type, payload, attempts, created_at, last_error)
VALUES ($1, $2, $3, $4, $5, $6, $7);
