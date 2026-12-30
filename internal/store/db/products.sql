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

-- name: AddStock :one
UPDATE products
SET stock = stock + @quantity, version = version + 1
WHERE id = @id
RETURNING *;

-- name: ProductExists :one
SELECT EXISTS(SELECT 1 FROM products WHERE id = $1);
