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
