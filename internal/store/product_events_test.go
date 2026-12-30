//go:build integration

package store

import (
	"encoding/json/v2"
	"errors"
	"testing"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/event"
	"github.com/alkmc/storefront/internal/pg/pgtest"
)

type (
	wantEvent struct {
		name      string
		eventType string
		version   int64
		quantity  int64
		stock     int64
	}
	outboxRowState struct {
		messageID uuid.UUID
		eventType string
		payload   []byte
	}
)

func TestPostgres_WritesEmitEventsInTx(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx := t.Context()
	id := seedProduct(t, storage, 5)
	if _, err := storage.Update(
		ctx, domain.Product{ID: domain.ProductID(id), Name: "Sedan", Price: testMoney(1200)},
	); err != nil {
		t.Fatalf("update: %v", err)
	}
	purchaseOrder(t, storage, domain.UserID(uuid.NewV7()), id)
	restockProduct(t, storage, uuid.NewV7(), id, 4)
	// the FK from orders blocks the delete, clear the order first to keep the full lifecycle
	migrator := pgtest.As(t, storage.pool, pgtest.Migrator)
	if _, err := migrator.Exec(ctx,
		`DELETE FROM orders WHERE product_id = $1`, id,
	); err != nil {
		t.Fatalf("clear orders: %v", err)
	}
	if err := storage.Delete(ctx, domain.ProductID(id)); err != nil {
		t.Fatalf("delete: %v", err)
	}

	wants := []wantEvent{
		{
			name:      "save",
			eventType: event.TypeCreated,
			version:   1,
			quantity:  0,
			stock:     5,
		},
		{
			name:      "update",
			eventType: event.TypeUpdated,
			version:   2,
			quantity:  0,
			stock:     5,
		},
		{
			name:      "purchase",
			eventType: event.TypePurchased,
			version:   3,
			quantity:  1,
			stock:     4,
		},
		{
			name:      "restock",
			eventType: event.TypeUpdated,
			version:   4,
			quantity:  0,
			stock:     8,
		},
		{
			name:      "delete",
			eventType: event.TypeDeleted,
			version:   5,
			quantity:  0,
			stock:     0,
		},
	}

	rows := outboxState(t, storage)
	if len(rows) != len(wants) {
		t.Fatalf("got %d outbox rows, want %d", len(rows), len(wants))
	}
	for i, want := range wants {
		checkEvent(t, rows[i], id, want)
	}
}

func TestPostgres_FailedWritesEmitNoEvents(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx := t.Context()

	if _, _, err := storage.CreateOrder(
		ctx, testOrder(uuid.NewV7(), uuid.NewV7(), 1), freshIdem(),
	); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("purchase of a missing product: got %v, want ErrNotFound", err)
	}
	if _, err := storage.Save(
		ctx, domain.Product{ID: domain.ProductID(uuid.NewV7()), Name: "Bike", Price: testMoney(-1)},
	); err == nil {
		t.Fatal("save with negative price: expected error")
	}

	if rows := outboxState(t, storage); len(rows) != 0 {
		t.Errorf("failed writes added %d outbox rows, want 0", len(rows))
	}
}

// outboxState returns all outbox rows in id order.
func outboxState(t *testing.T, storage *Postgres) []outboxRowState {
	t.Helper()
	rows, err := storage.pool.Query(t.Context(),
		`SELECT message_id, event_type, payload FROM outbox ORDER BY id`)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	defer rows.Close()

	var out []outboxRowState
	for rows.Next() {
		var r outboxRowState
		if err := rows.Scan(&r.messageID, &r.eventType, &r.payload); err != nil {
			t.Fatalf("scan outbox: %v", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("outbox rows: %v", err)
	}
	return out
}

// checkEvent compares a stored outbox row and its payload with the event the write should emit.
func checkEvent(t *testing.T, row outboxRowState, productID uuid.UUID, want wantEvent) {
	t.Helper()
	if row.eventType != want.eventType {
		t.Errorf("%s: got type %q, want %q", want.name, row.eventType, want.eventType)
	}

	var e event.Event
	if err := json.Unmarshal(row.payload, &e); err != nil {
		t.Fatalf("%s: unmarshal payload: %v", want.name, err)
	}
	if e.EventID != row.messageID {
		t.Errorf("%s: payload eventId %s != message_id %s", want.name, e.EventID, row.messageID)
	}
	if e.ProductID != productID {
		t.Errorf("%s: got productId %s, want %s", want.name, e.ProductID, productID)
	}
	if e.Version != want.version {
		t.Errorf("%s: got version %d, want %d", want.name, e.Version, want.version)
	}
	if e.Quantity != want.quantity || e.Stock != want.stock {
		t.Errorf("%s: got quantity/stock %d/%d, want %d/%d",
			want.name, e.Quantity, e.Stock, want.quantity, want.stock)
	}
	if e.OccurredAt.IsZero() {
		t.Errorf("%s: occurredAt is zero", want.name)
	}
}
