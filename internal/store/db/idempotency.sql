-- name: ClaimIdempotencyKey :execrows
INSERT INTO idempotency_keys (user_id, key, request_hash, expires_at)
VALUES (@user_id, @key, @request_hash, now() + make_interval(secs => @expires_in_seconds))
ON CONFLICT (user_id, key) DO UPDATE
SET request_hash = EXCLUDED.request_hash,
    order_id = NULL,
    expires_at = EXCLUDED.expires_at
WHERE idempotency_keys.expires_at < now();

-- name: GetIdempotencyHash :one
SELECT request_hash
FROM idempotency_keys
WHERE user_id = $1 AND key = $2;

-- name: GetIdempotentOrder :one
SELECT o.*
FROM idempotency_keys ik
JOIN orders o ON o.id = ik.order_id
WHERE ik.user_id = $1 AND ik.key = $2;

-- name: LinkIdempotencyKey :exec
UPDATE idempotency_keys
SET order_id = $3
WHERE user_id = $1 AND key = $2;

-- name: PurgeIdempotencyKeys :execrows
DELETE FROM idempotency_keys
WHERE expires_at < now();
