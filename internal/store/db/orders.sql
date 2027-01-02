-- name: PlaceOrder :one
WITH placed AS (
    INSERT INTO orders (id, user_id, product_id, quantity, unit_price_minor, currency)
    VALUES (@id, @user_id, @product_id, @quantity, @unit_price_minor, @currency)
    RETURNING created_at
), linked AS (
    UPDATE idempotency_keys
    SET order_id = @id
    WHERE user_id = @user_id AND key = @key
), queued AS (
    INSERT INTO outbox (message_id, event_type, payload)
    VALUES (@message_id, @event_type, @payload)
)
SELECT created_at FROM placed;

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
