package store

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/alkmc/storefront/internal/event"
	"github.com/alkmc/storefront/internal/store/db"
)

const (
	// OutboxChannel is the LISTEN/NOTIFY channel that wakes the outbox relay.
	OutboxChannel = "outbox_wakeup"

	// finalizeTimeout lets a stopping relay still record what it published.
	finalizeTimeout = 5 * time.Second
)

// failedRow pairs a row with the publish error that prevented its delivery.
type failedRow struct {
	row db.ClaimOutboxRow
	err error
}

// DrainBatch claims, publishes, and settles due outbox rows in one tx, the row locks are the claim.
// The bool reports a full claim, meaning more rows are likely waiting.
func (pg *Postgres) DrainBatch(
	ctx context.Context,
	batchSize, maxAttempts int,
	publish func(context.Context, event.Record) error,
) (int, bool, error) {
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return 0, false, fmt.Errorf("outbox begin: %w", err)
	}
	defer func() {
		_ = tx.Rollback(context.WithoutCancel(ctx))
	}()

	q := pg.queries.WithTx(tx)
	batch, err := claimOutbox(ctx, q, batchSize)
	if err != nil || len(batch) == 0 {
		return 0, false, err
	}

	sent, failed := publishBatch(ctx, batch, publish)
	retry, dead, transientErr := classifyFailures(failed, maxAttempts)

	finalizeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeTimeout)
	defer cancel()

	if err := deleteOutbox(finalizeCtx, q, sent); err != nil {
		return 0, false, err
	}
	if err := bumpAttempts(finalizeCtx, q, rowIDs(retry)); err != nil {
		return 0, false, err
	}
	if err := deadLetter(finalizeCtx, q, dead); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(finalizeCtx); err != nil {
		return 0, false, fmt.Errorf("outbox commit: %w", err)
	}

	pg.logRetries(ctx, retry, maxAttempts)
	pg.logDeadLetters(ctx, dead, maxAttempts)

	return len(sent), len(batch) == batchSize, transientErr
}

// insertOutbox stores one pending event and schedules a relay wakeup within the caller's tx.
func insertOutbox(ctx context.Context, q *db.Queries, e event.Event) error {
	payload, err := json.Marshal(e)
	if err != nil {
		return fmt.Errorf("marshal event: %w", err)
	}
	if err := q.InsertOutbox(ctx, db.InsertOutboxParams{
		MessageID: e.EventID, EventType: e.Type, Payload: payload,
	}); err != nil {
		return fmt.Errorf("insert outbox: %w", err)
	}
	// NOTIFY is delivered only after commit, so the relay always wakes to a visible row.
	if err := q.NotifyOutbox(ctx, OutboxChannel); err != nil {
		return fmt.Errorf("notify outbox: %w", err)
	}
	return nil
}

// claimOutbox locks and returns up to n due rows, skipping rows another relay holds.
func claimOutbox(ctx context.Context, q *db.Queries, n int) ([]db.ClaimOutboxRow, error) {
	rows, err := q.ClaimOutbox(ctx, int64(n))
	if err != nil {
		return nil, fmt.Errorf("outbox claim: %w", err)
	}
	return rows, nil
}

// publishBatch publishes rows in order, only a transient failure stops the batch (keeps the tx short).
func publishBatch(
	ctx context.Context, batch []db.ClaimOutboxRow, publish func(context.Context, event.Record) error,
) (sent []int64, failed []failedRow) {
	for _, row := range batch {
		err := publish(ctx, event.Record{MessageID: row.MessageID, Type: row.EventType, Payload: row.Payload})
		if err == nil {
			sent = append(sent, row.ID)
			continue
		}
		failed = append(failed, failedRow{row: row, err: err})
		if !errors.Is(err, event.ErrUndeliverable) {
			break
		}
	}
	return sent, failed
}

// classifyFailures exempts the transient error from the attempt count and returns it.
func classifyFailures(failed []failedRow, maxAttempts int) (retry, dead []failedRow, transient error) {
	for _, f := range failed {
		switch {
		case !errors.Is(f.err, event.ErrUndeliverable):
			transient = f.err
		case int(f.row.Attempts)+1 >= maxAttempts:
			dead = append(dead, f)
		default:
			retry = append(retry, f)
		}
	}
	return retry, dead, transient
}

// logRetries warns only because the backoff delivers these rows without anyone stepping in.
func (pg *Postgres) logRetries(ctx context.Context, rows []failedRow, maxAttempts int) {
	for _, f := range rows {
		pg.log.LogAttrs(ctx, slog.LevelWarn, "outbox event undeliverable, retry scheduled",
			failureAttrs(f, maxAttempts)...)
	}
}

// logDeadLetters logs at error because only a manual replay delivers a dead-lettered row.
func (pg *Postgres) logDeadLetters(ctx context.Context, rows []failedRow, maxAttempts int) {
	for _, f := range rows {
		pg.log.LogAttrs(ctx, slog.LevelError, "outbox event moved to outbox_dead",
			failureAttrs(f, maxAttempts)...)
	}
}

// failureAttrs carries what an operator needs to find the event and judge its replay.
func failureAttrs(f failedRow, maxAttempts int) []slog.Attr {
	return []slog.Attr{
		slog.String("message_id", f.row.MessageID.String()),
		slog.String("event_type", f.row.EventType),
		slog.Int("attempts", int(f.row.Attempts)+1),
		slog.Int("max_attempts", maxAttempts),
		slog.Any("error", f.err),
	}
}

// rowIDs lists the ids of failed rows.
func rowIDs(rows []failedRow) []int64 {
	ids := make([]int64, len(rows))
	for i, f := range rows {
		ids[i] = f.row.ID
	}
	return ids
}

// deleteOutbox removes the published rows.
func deleteOutbox(ctx context.Context, q *db.Queries, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	if err := q.DeleteOutbox(ctx, ids); err != nil {
		return fmt.Errorf("outbox delete: %w", err)
	}
	return nil
}

// bumpAttempts backs off the next retry exponentially and increments the counter.
func bumpAttempts(ctx context.Context, q *db.Queries, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	if err := q.BumpOutbox(ctx, ids); err != nil {
		return fmt.Errorf("outbox attempts: %w", err)
	}
	return nil
}

// deadLetter moves poison rows to outbox_dead and removes them from outbox.
func deadLetter(ctx context.Context, q *db.Queries, rows []failedRow) error {
	ids := make([]int64, 0, len(rows))
	for _, f := range rows {
		r := f.row
		if err := q.InsertDeadOutbox(ctx, db.InsertDeadOutboxParams{
			ID:        r.ID,
			MessageID: r.MessageID,
			EventType: r.EventType,
			Payload:   r.Payload,
			Attempts:  r.Attempts + 1,
			CreatedAt: r.CreatedAt,
			LastError: f.err.Error(),
		}); err != nil {
			return fmt.Errorf("outbox dead-letter: %w", err)
		}
		ids = append(ids, r.ID)
	}
	return deleteOutbox(ctx, q, ids)
}
