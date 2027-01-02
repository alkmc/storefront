-- name: InsertOutbox :exec
INSERT INTO outbox (message_id, event_type, payload)
VALUES (@message_id, @event_type, @payload);
