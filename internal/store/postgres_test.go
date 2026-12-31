//go:build integration

package store

import (
	"context"
	"testing"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/domain"
	"github.com/alkmc/storefront/internal/outbox"
	"github.com/alkmc/storefront/internal/pg"
	"github.com/alkmc/storefront/internal/store/db"
	"github.com/jackc/pgx/v5"
)

func TestPostgres_CommitIgnoresCancellation(t *testing.T) {
	storage := setupTestContainerDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	id := uuid.NewV7()

	err := storage.withTx(ctx, func(_ pgx.Tx, q *db.Queries) error {
		defer cancel()
		_, err := q.InsertProduct(ctx, db.InsertProductParams{
			ID: domain.ProductID(id), Name: "Widget", PriceMinor: 1000, Currency: domain.CurrencyPLN, Stock: 5,
		})
		return err
	})
	if err != nil {
		t.Fatalf("commit after cancellation: %v", err)
	}
	if s := productStock(t, storage, id); s != 5 {
		t.Errorf("stock %d, want 5", s)
	}
}

// TestPostgres_WriteWakesRelay listens the way the relay does, a missed wakeup ends in the ctx deadline.
func TestPostgres_WriteWakesRelay(t *testing.T) {
	storage := setupTestContainerDB(t)
	listener := pg.NewListener(storage.pool, outbox.Channel)
	defer listener.Close()
	if err := listener.Await(t.Context(), 50*time.Millisecond); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	seedProduct(t, storage, 5)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := listener.Await(ctx, time.Hour); err != nil {
		t.Fatalf("no wakeup after a write: %v", err)
	}
}
