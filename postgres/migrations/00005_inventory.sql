-- +goose Up
CREATE SCHEMA inventory;

CREATE TABLE inventory.products (
    product_id UUID PRIMARY KEY,
    version BIGINT NOT NULL,
    stock BIGINT NOT NULL CHECK (stock >= 0),
    sold BIGINT NOT NULL CHECK (sold >= 0),
    deleted BOOLEAN NOT NULL
);

CREATE TABLE inventory.processed_events (
    event_id UUID PRIMARY KEY,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

GRANT USAGE ON SCHEMA inventory TO event_consumer;
GRANT SELECT, INSERT, UPDATE ON inventory.products TO event_consumer;
GRANT SELECT, INSERT ON inventory.processed_events TO event_consumer;

-- +goose Down
DROP TABLE IF EXISTS inventory.processed_events;
DROP TABLE IF EXISTS inventory.products;
DROP SCHEMA IF EXISTS inventory;
