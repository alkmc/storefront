-- name: ApplyEvents :batchexec
WITH new_event AS (
    INSERT INTO inventory.processed_events (event_id)
    VALUES (@event_id)
    ON CONFLICT DO NOTHING
    RETURNING event_id
)
INSERT INTO inventory.products AS p (product_id, version, stock, sold, deleted)
SELECT @product_id, @version, @stock, @quantity, @deleted
FROM new_event
ON CONFLICT (product_id) DO UPDATE
SET stock = CASE WHEN EXCLUDED.version > p.version THEN EXCLUDED.stock ELSE p.stock END,
    deleted = CASE WHEN EXCLUDED.version > p.version THEN EXCLUDED.deleted ELSE p.deleted END,
    version = GREATEST(EXCLUDED.version, p.version),
    sold = p.sold + EXCLUDED.sold;
