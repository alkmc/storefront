-- name: InsertProduct :one
INSERT INTO products (id, name, price_minor, currency, stock)
VALUES ($1, $2, $3, $4, $5)
RETURNING version;

-- name: GetProduct :one
SELECT *
FROM products
WHERE id = $1;

-- name: ListProducts :many
SELECT *
FROM products
ORDER BY id
LIMIT $1;

-- name: ListProductsAfter :many
SELECT *
FROM products
WHERE id > $1
ORDER BY id
LIMIT $2;

-- name: UpdateProduct :one
UPDATE products
SET name = $2, price_minor = $3, currency = $4, version = version + 1
WHERE id = $1
RETURNING *;

-- name: DeleteProduct :one
DELETE FROM products
WHERE id = $1
RETURNING version + 1 AS version;

-- name: PurchaseProduct :one
UPDATE products
SET stock = stock - @quantity, version = version + 1
WHERE id = @id AND stock >= @quantity
RETURNING *;

-- name: ProductExists :one
SELECT EXISTS(SELECT 1 FROM products WHERE id = $1);

-- name: InsertOutbox :exec
WITH inserted AS (
    INSERT INTO outbox (message_id, event_type, payload)
    VALUES (@message_id, @event_type, @payload)
)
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

-- name: InsertOrder :one
INSERT INTO orders (id, user_id, product_id, quantity, unit_price_minor, currency)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING created_at;

-- name: GetOrder :one
SELECT *
FROM orders
WHERE id = $1 AND user_id = $2;

-- name: ListOrders :many
SELECT *
FROM orders
WHERE user_id = $1
ORDER BY id DESC
LIMIT $2;

-- name: ListOrdersAfter :many
SELECT *
FROM orders
WHERE user_id = $1 AND id < $2
ORDER BY id DESC
LIMIT $3;

-- name: ClaimIdempotencyKey :execrows
INSERT INTO idempotency_keys (user_id, key, request_hash, expires_at)
VALUES (@user_id, @key, @request_hash, now() + make_interval(secs => @expires_in_seconds))
ON CONFLICT (user_id, key) DO UPDATE
SET request_hash = EXCLUDED.request_hash,
    order_id = NULL,
    expires_at = EXCLUDED.expires_at
WHERE idempotency_keys.expires_at < now();

-- name: GetIdempotentOrder :one
SELECT ik.request_hash, sqlc.embed(o)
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

