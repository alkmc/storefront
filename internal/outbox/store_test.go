//go:build integration

package outbox

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"testing"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/event"
	"github.com/alkmc/storefront/internal/outbox/db"
	"github.com/alkmc/storefront/internal/pg"
	"github.com/alkmc/storefront/internal/pg/pgtest"
)

type outboxRowState struct {
	messageID uuid.UUID
	eventType string
	attempts  int32
	due       bool
}

func TestOutbox_DrainPublishesAndDeletes(t *testing.T) {
	storage := newTestStore(t, Config{BatchSize: 10, MaxAttempts: 3})
	ctx := t.Context()

	seedOutboxRows(t, storage, event.TypeCreated, event.TypeCreated, event.TypeCreated)

	var published []event.Record
	n, full, err := storage.DrainBatch(ctx, eachRecord(func(_ context.Context, r event.Record) error {
		published = append(published, r)
		return nil
	}))
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != 3 || len(published) != 3 {
		t.Fatalf("got n=%d published=%d, want 3", n, len(published))
	}
	if full {
		t.Error("a partial batch was reported as full")
	}
	for i, r := range published {
		if r.MessageID == uuid.Nil() {
			t.Errorf("record %d: zero message id", i)
		}
		if r.Type != event.TypeCreated {
			t.Errorf("record %d: got type %q, want %q", i, r.Type, event.TypeCreated)
		}
		if !jsontext.Value(r.Payload).IsValid() {
			t.Errorf("record %d: invalid payload %q", i, r.Payload)
		}
	}
	if got := outboxState(t, storage); len(got) != 0 {
		t.Errorf("outbox not drained: %d rows left", len(got))
	}
}

func TestOutbox_TransientFailureKeepsRowDue(t *testing.T) {
	storage := newTestStore(t, Config{BatchSize: 10, MaxAttempts: 3})
	ctx := t.Context()

	seedOutboxRows(t, storage, event.TypeCreated, event.TypeCreated)

	// First row publishes, the second hits a "broker down" error.
	var calls int
	n, _, err := storage.DrainBatch(ctx, eachRecord(func(context.Context, event.Record) error {
		calls++
		if calls == 2 {
			return errors.New("broker down")
		}
		return nil
	}))
	if err == nil {
		t.Fatal("expected joined transient error")
	}
	if n != 1 {
		t.Fatalf("got n=%d, want 1", n)
	}

	// The published row is committed, the failed one stays untouched and still due.
	rows := outboxState(t, storage)
	if len(rows) != 1 {
		t.Fatalf("got %d outbox rows, want 1", len(rows))
	}
	if rows[0].attempts != 0 {
		t.Errorf("transient failure bumped attempts: got %d, want 0", rows[0].attempts)
	}
	if !rows[0].due {
		t.Error("transient failure delayed next_attempt_at")
	}

	n, _, err = storage.DrainBatch(ctx, eachRecord(func(context.Context, event.Record) error { return nil }))
	if err != nil || n != 1 {
		t.Fatalf("redrain: got n=%d err=%v, want 1 <nil>", n, err)
	}
}

// TestOutbox_DrainFinalizesAfterCancel stops the relay after the first publish, like a shutdown.
func TestOutbox_DrainFinalizesAfterCancel(t *testing.T) {
	storage := newTestStore(t, Config{BatchSize: 10, MaxAttempts: 3})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	seedOutboxRows(t, storage, event.TypeCreated, event.TypeCreated, event.TypeCreated)

	var calls int
	n, _, err := storage.DrainBatch(ctx, eachRecord(func(ctx context.Context, _ event.Record) error {
		calls++
		if calls == 1 {
			cancel()
			return nil
		}
		return ctx.Err()
	}))
	if err == nil {
		t.Fatal("expected the canceled publish to surface as an error")
	}
	if n != 1 {
		t.Fatalf("got n=%d, want 1", n)
	}

	if rows := outboxState(t, storage); len(rows) != 2 {
		t.Fatalf("got %d outbox rows, want 2", len(rows))
	}
}

func TestOutbox_PoisonDeadLettersAfterMaxAttempts(t *testing.T) {
	const maxAttempts = 2
	storage := newTestStore(t, Config{BatchSize: 10, MaxAttempts: maxAttempts})
	ctx := t.Context()

	seedOutboxRows(t, storage, event.TypeCreated, event.TypeUpdated)
	poisonCreated := eachRecord(func(_ context.Context, r event.Record) error {
		if r.Type == event.TypeCreated {
			return fmt.Errorf("%w: unroutable", event.ErrUndeliverable)
		}
		return nil
	})

	// Poison does not stop the batch and costs an attempt with backoff.
	n, _, err := storage.DrainBatch(ctx, poisonCreated)
	if err != nil {
		t.Fatalf("drain: %v", err)
	}
	if n != 1 {
		t.Fatalf("got n=%d, want 1", n)
	}
	rows := outboxState(t, storage)
	if len(rows) != 1 || rows[0].eventType != event.TypeCreated {
		t.Fatalf("unexpected outbox state: %+v", rows)
	}
	if rows[0].attempts != 1 {
		t.Errorf("got attempts %d, want 1", rows[0].attempts)
	}
	if rows[0].due {
		t.Error("poison row not backed off")
	}

	// Not due yet: nothing to claim.
	if n, _, err := storage.DrainBatch(ctx, poisonCreated); n != 0 || err != nil {
		t.Fatalf("backed-off drain: got n=%d err=%v, want 0 <nil>", n, err)
	}

	// At maxAttempts the row moves to outbox_dead with its last error.
	makeOutboxDue(t, storage)
	if _, _, err := storage.DrainBatch(ctx, poisonCreated); err != nil {
		t.Fatalf("final drain: %v", err)
	}
	if rows := outboxState(t, storage); len(rows) != 0 {
		t.Errorf("outbox not empty: %+v", rows)
	}

	var (
		eventType string
		attempts  int32
		lastError string
	)
	migrator := pgtest.As(t, storage.pool, pgtest.Migrator)
	row := migrator.QueryRow(ctx, `SELECT event_type, attempts, last_error FROM outbox_dead`)
	if err := row.Scan(&eventType, &attempts, &lastError); err != nil {
		t.Fatalf("scan outbox_dead: %v", err)
	}
	if eventType != event.TypeCreated || attempts != maxAttempts {
		t.Errorf("got dead row %s/%d, want %s/%d", eventType, attempts, event.TypeCreated, maxAttempts)
	}
	if lastError == "" {
		t.Error("last_error is empty")
	}
}

// TestOutbox_DrainSkipsLockedRows drains beside an open claim, with a deadline so a lock wait fails.
func TestOutbox_DrainSkipsLockedRows(t *testing.T) {
	storage := newTestStore(t, Config{BatchSize: 1, MaxAttempts: 3})
	seedOutboxRows(t, storage, event.TypeCreated, event.TypeCreated)
	held := holdClaim(t, storage)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var published uuid.UUID
	n, full, err := storage.DrainBatch(ctx, eachRecord(func(_ context.Context, r event.Record) error {
		published = r.MessageID
		return nil
	}))
	if err != nil || n != 1 {
		t.Fatalf("drain beside a held claim: got n=%d err=%v, want 1 <nil>", n, err)
	}
	if published == held {
		t.Errorf("published %v, which another relay holds", held)
	}
	if !full {
		t.Error("a full batch was reported as partial")
	}
}

// TestOutbox_DrainUsesOneConnection fails at the deadline once a drain needs a second connection.
func TestOutbox_DrainUsesOneConnection(t *testing.T) {
	storage := newTestStore(t, Config{BatchSize: 10, MaxAttempts: 3})
	seedOutboxRows(t, storage, event.TypeCreated, event.TypeCreated)

	cfg := pg.Config{DSN: storage.pool.Config().ConnString(), MaxConns: 1}
	pool, err := pg.Open(t.Context(), cfg)
	if err != nil {
		t.Fatalf("open the relay pool: %v", err)
	}
	defer pool.Close()
	relay := newStore(pool, storage.cfg, noLog)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	publish := eachRecord(func(context.Context, event.Record) error { return nil })
	n, _, err := relay.DrainBatch(ctx, publish)
	if err != nil || n != 2 {
		t.Fatalf("drain on one connection: got n=%d err=%v, want 2 <nil>", n, err)
	}
}

// newTestStore logs in as api_server, the account the relay runs under.
func newTestStore(t *testing.T, cfg Config) *pgStore {
	t.Helper()
	return newStore(pgtest.MigratedPool(t, pgtest.APIServer), cfg, noLog)
}

// eachRecord answers a batch by asking publish about its records one by one.
func eachRecord(
	publish func(context.Context, event.Record) error,
) func(context.Context, []event.Record) []error {
	return func(ctx context.Context, records []event.Record) []error {
		errs := make([]error, len(records))
		for i, r := range records {
			errs[i] = publish(ctx, r)
		}
		return errs
	}
}

// outboxState returns all outbox rows in id order.
func outboxState(t *testing.T, storage *pgStore) []outboxRowState {
	t.Helper()
	rows, err := storage.pool.Query(t.Context(),
		`SELECT message_id, event_type, attempts, next_attempt_at <= now()
		 FROM outbox ORDER BY id`)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	defer rows.Close()

	var out []outboxRowState
	for rows.Next() {
		var r outboxRowState
		if err := rows.Scan(
			&r.messageID, &r.eventType, &r.attempts, &r.due,
		); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("outbox rows: %v", err)
	}
	return out
}

// seedOutboxRows commits one event per type through Insert, the way a store write does.
func seedOutboxRows(t *testing.T, storage *pgStore, eventTypes ...string) {
	t.Helper()
	tx, err := storage.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()

	for i, typ := range eventTypes {
		if err := Insert(
			t.Context(), tx, event.Event{EventID: uuid.NewV7(), Type: typ},
		); err != nil {
			t.Fatalf("seed outbox row %d: %v", i, err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// makeOutboxDue clears every row's retry backoff.
func makeOutboxDue(t *testing.T, storage *pgStore) {
	t.Helper()
	if _, err := storage.pool.Exec(
		t.Context(),
		`UPDATE outbox SET next_attempt_at = now()`,
	); err != nil {
		t.Fatalf("reset next_attempt_at: %v", err)
	}
}

// holdClaim claims one row the way a relay does and keeps its tx open until the test ends.
func holdClaim(t *testing.T, storage *pgStore) uuid.UUID {
	t.Helper()
	tx, err := storage.pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) })

	rows, err := claimOutbox(t.Context(), db.New(tx), 1)
	if err != nil || len(rows) != 1 {
		t.Fatalf("hold claim: got %d rows err=%v, want 1 <nil>", len(rows), err)
	}
	return rows[0].MessageID
}
